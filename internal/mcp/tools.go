package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"modavd/internal/appproxy"
	"modavd/internal/avd"
	"modavd/internal/emu"
	"modavd/internal/errs"
	"modavd/internal/root"
)

// toolDef is one tool: the wire definition (exported fields, as tools/list sends it) plus how to run it.
type toolDef struct {
	Name         string         `json:"name"`
	Title        string         `json:"title,omitempty"`
	Description  string         `json:"description"`
	InputSchema  map[string]any `json:"inputSchema"`
	OutputSchema map[string]any `json:"outputSchema,omitempty"`
	Annotations  *annotations   `json:"annotations,omitempty"`
	Meta         map[string]any `json:"_meta,omitempty"`

	props    []string // accepted argument names, in schema order
	required []string
	run      func(ctx context.Context, b backend, a args, progress func(emu.Progress)) (any, error)
	// keep: the tool writes files and does not stop half way on cancellation; at shutdown it is given time to finish
	// instead of being canceled (see server.shutdown).
	keep bool
}

// finishing marks t as keep.
func finishing(t *toolDef) *toolDef {
	t.keep = true
	return t
}

// annotations are hints for the client (Claude Code runs readOnly calls in parallel, asks before destructive ones).
type annotations struct {
	ReadOnlyHint    *bool `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool `json:"destructiveHint,omitempty"`
	IdempotentHint  *bool `json:"idempotentHint,omitempty"`
	OpenWorldHint   *bool `json:"openWorldHint,omitempty"`
}

func readOnly() *annotations {
	return &annotations{ReadOnlyHint: ptr(true), OpenWorldHint: ptr(false)}
}

func mutating(destructive, idempotent bool) *annotations {
	return &annotations{ReadOnlyHint: ptr(false), DestructiveHint: ptr(destructive), IdempotentHint: ptr(idempotent),
		OpenWorldHint: ptr(false)}
}

func ptr[T any](v T) *T { return &v }

// prop is one argument of a tool.
type prop struct {
	name     string
	required bool
	schema   map[string]any
}

const maxTimeoutS = 3600

func indexProp(required bool) prop {
	// The hole at ReservedIndex is left to the description and the manager's check: plain keywords only, so every
	// client's schema converter takes it.
	return prop{"index", required, map[string]any{
		"type": "integer", "minimum": 0, "maximum": root.MaxIndex,
		"description": fmt.Sprintf("Instance index, 0-%d except %d (the instance %s<index>).", root.MaxIndex,
			root.ReservedIndex, root.AvdNamePrefix),
	}}
}

func memoryProp(desc string) prop {
	return prop{"memory_mb", false, map[string]any{"type": "integer", "enum": avd.MemoryChoicesMB, "description": desc}}
}

func cpuProp(desc string) prop {
	return prop{"cpu", false, map[string]any{"type": "integer", "enum": avd.CPUChoices, "description": desc}}
}

func fpsProp(desc string) prop {
	// no enum and no maximum: another value is taken to a step (avd.ValidateFPS), not refused (ModAVD/ModAVD#286)
	return prop{"fps", false, map[string]any{"type": "integer", "minimum": avd.MinFPS, "description": desc}}
}

func resolutionProp(desc string) prop {
	return prop{"resolution", false, map[string]any{"type": "integer", "enum": avd.ResolutionChoices, "description": desc}}
}

func dpiProp(desc string) prop {
	return prop{"dpi", false, map[string]any{"type": "integer", "enum": append([]int{0}, avd.DPIChoices...), "description": desc}}
}

func orientationProp(desc string) prop {
	return prop{"orientation", false, map[string]any{"type": "string", "enum": avd.OrientationChoices, "description": desc}}
}

func timeoutProp(def time.Duration, desc string) prop {
	return prop{"timeout_s", false, map[string]any{"type": "integer", "minimum": 1, "maximum": maxTimeoutS,
		"default": int(def / time.Second), "description": desc}}
}

func newTool(name, title, desc string, ann *annotations, out reflect.Type, props []prop,
	run func(ctx context.Context, b backend, a args, progress func(emu.Progress)) (any, error)) *toolDef {
	properties := map[string]any{}
	t := &toolDef{Name: name, Title: title, Description: desc, Annotations: ann, run: run}
	for _, p := range props {
		properties[p.name] = p.schema
		t.props = append(t.props, p.name)
		if p.required {
			t.required = append(t.required, p.name)
		}
	}
	t.InputSchema = map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(t.required) > 0 {
		t.InputSchema["required"] = t.required
	}
	if out != nil {
		t.OutputSchema = schemaOf(out)
		diagnosticToolSchema(name, t.OutputSchema)
	}
	return t
}

// toolDefs is the fixed tool list, in the order tools/list returns it. The root is never an argument: it is fixed
// by the server's --root, so the model cannot point a tool at another root (the production one).
func toolDefs() []*toolDef {
	return []*toolDef{
		newTool("list_instances", "List instances",
			"List every ModAVD instance under the server's root (fixed by --root) with its status (offline / "+
				"starting / online), adb serial and address, ports, diagnostics logging state and the options of its next boot. "+
				"online means Android has booted and the setup after that boot is done; until then the status is starting, with "+
				"setup_step and setup_progress (0-100); at most 60 s after the setup began it reads online anyway "+
				"(setup_unfinished names the step still running). Wait for online before working on an instance.",
			readOnly(), reflect.TypeFor[emu.ListResult](), nil,
			func(ctx context.Context, b backend, a args, _ func(emu.Progress)) (any, error) {
				return b.List(ctx)
			}),

		newTool("get_instance", "Get instance",
			"Get one instance by index: status, adb serial and address, ports, screenshot shared memory and the "+
				"options of its next boot. status online means Android has booted and the setup after that boot is "+
				"done (see list_instances: setup_step, setup_progress, setup_unfinished).",
			readOnly(), reflect.TypeFor[emu.InstanceInfo](), []prop{indexProp(true)},
			func(ctx context.Context, b backend, a args, _ func(emu.Progress)) (any, error) {
				i, err := a.reqInt("index")
				if err != nil {
					return nil, err
				}
				return b.Info(ctx, i)
			}),

		newTool("check_host", "Check host",
			"Run the host checks a boot depends on: root path, components, emulator build, CPU acceleration, "+
				"Vulkan driver and free disk. ready=false means a blocking check failed; each item says why and "+
				"what to do. Can take up to a minute. Host memory is not checked: a boot the host cannot give the "+
				"instance's memory fails with insufficient_memory.",
			readOnly(), reflect.TypeFor[emu.CheckResult](), []prop{
				{"memory_mb", false, map[string]any{"type": "integer", "minimum": 1, "default": avd.DefaultMemoryMB,
					"description": "Ignored; kept so older callers still work (host memory is not checked)."}},
				{"refresh", false, map[string]any{"type": "boolean", "default": false,
					"description": "Run the acceleration check and the Vulkan probe again instead of using results " +
						"cached by this server (acceleration 2 min, Vulkan 10 min)."}},
			},
			func(ctx context.Context, b backend, a args, _ func(emu.Progress)) (any, error) {
				var opt emu.CheckOptions
				mem, err := a.optInt("memory_mb")
				if err != nil {
					return nil, err
				}
				refresh, err := a.optBool("refresh")
				if err != nil {
					return nil, err
				}
				opt.Refresh = refresh != nil && *refresh
				if mem != nil {
					if *mem <= 0 {
						return nil, errs.New(errs.InvalidArgument, "memory_mb 必须是正整数")
					}
					opt.MemoryMB = *mem
				}
				return b.Check(ctx, opt)
			}),

		finishing(newTool("create_instance", "Create instance",
			fmt.Sprintf("Create a new instance and set it up: one headless boot runs the boot setup, the host IME, the "+
				"first-boot setup and the arm64 execution bridge, then a normal shutdown. Takes a few minutes (progress "+
				"notifications with a progressToken, counted by the steps done); returns the stopped, ready instance. "+
				"Until then its status is creating, with creation_progress (0-100) in get_instance / list_instances; a "+
				"failed setup leaves create_failed (retry with the CLI's create --resume, or delete it). "+
				"Omitted options take the defaults (%d MB memory, %d CPU "+
				"cores, automatic data disk, %d fps); index defaults to the smallest free one. Memory and CPU "+
				"only accept the listed steps; the data partition can later only be made larger (update_instance).",
				avd.DefaultMemoryMB, avd.DefaultCPU, avd.DefaultFPS),
			mutating(false, false), reflect.TypeFor[emu.InstanceInfo](), []prop{
				{"title", false, map[string]any{"type": "string",
					"description": "Display name; default: the instance name (" + root.AvdNamePrefix + "<index>)."}},
				indexProp(false),
				memoryProp("Guest memory in MB."),
				cpuProp("CPU cores."),
				{"data_partition_gb", false, map[string]any{"type": "integer", "minimum": avd.MinDataPartitionGB,
					"maximum": avd.MaxDataPartitionGB, "description": fmt.Sprintf("A fixed size of the data partition (games) "+
						"in GB. Omitted: automatic data disk (%d GB from the start; the disk image is sparse, so the host only "+
						"pays for what is written).", avd.AutoDataPartitionGB)}},
				fpsProp("Display refresh rate in Hz: 15, 30 or 60 (default 60; 30 for games locked at 30 fps, 15 for idling). " +
					"Another value goes to the nearest step below (1-14: 15, above 60: 60) and is logged."),
				resolutionProp("Display preset: 1080 = 1920×1080 / DPI 280 (default), 720 = 1280×720 / DPI 240."),
				dpiProp("Display density; 0 (default) = the resolution's own (720p 240, 1080p 280)."),
				orientationProp("landscape (default) or portrait. Automation such as MAA needs landscape."),
			},
			func(ctx context.Context, b backend, a args, progress func(emu.Progress)) (any, error) {
				var req emu.CreateRequest
				title, err := a.optString("title")
				if err != nil {
					return nil, err
				}
				if title != nil {
					req.Title = *title
				}
				if req.Index, err = a.optInt("index"); err != nil {
					return nil, err
				}
				if req.MemoryMB, err = a.optInt("memory_mb"); err != nil {
					return nil, err
				}
				if req.CPU, err = a.optInt("cpu"); err != nil {
					return nil, err
				}
				if req.DataPartitionGB, err = a.optInt("data_partition_gb"); err != nil {
					return nil, err
				}
				if req.FPS, err = a.optInt("fps"); err != nil {
					return nil, err
				}
				if req.Resolution, err = a.optInt("resolution"); err != nil {
					return nil, err
				}
				if req.DPI, err = a.optInt("dpi"); err != nil {
					return nil, err
				}
				if req.Orientation, err = a.optString("orientation"); err != nil {
					return nil, err
				}
				if progress != nil {
					req.Progress = func(p emu.Progress) {
						if p.Step != "done" {
							p.Message = fmt.Sprintf("新建中 %d%%：%s", p.Percent(), p.Message)
						}
						progress(p)
					}
				}
				return b.Create(ctx, req)
			})),

		finishing(newTool("update_instance", "Update instance",
			"Change the title, memory, CPU cores, frame rate, resolution, DPI, orientation, data disk (a fixed size or automatic), sound or background app retention of an instance. The changes take "+
				"effect at its next boot (applies_next_boot=true when it is running now).",
			mutating(true, true), reflect.TypeFor[emu.UpdateResult](), []prop{
				indexProp(true),
				{"title", false, map[string]any{"type": "string", "description": "New display name."}},
				memoryProp("New guest memory in MB."),
				cpuProp("New CPU core count."),
				fpsProp("New display refresh rate in Hz: 15, 30 or 60. Another value goes to the nearest step below " +
					"(1-14: 15, above 60: 60); the result's warnings say so."),
				resolutionProp("Display preset: 1080 = 1920×1080 / DPI 280, 720 = 1280×720 / DPI 240. Preserves orientation and DPI; next boot."),
				dpiProp("New display density; 0 = the resolution's own again (720p 240, 1080p 280). Next boot."),
				orientationProp("New orientation: landscape or portrait. Automation such as MAA needs landscape. Next boot."),
				{"data_partition_gb", false, map[string]any{"type": "integer", "minimum": avd.MinDataPartitionGB,
					"maximum": avd.MaxDataPartitionGB, "description": "New data partition size in GB; can only be " +
						"raised, and the data disk then keeps this size (manual). Game data is kept: the emulator grows the " +
						"disk at the next boot and the file system is grown online after it."}},
				{"data_disk_auto", false, map[string]any{"type": "boolean", "description": fmt.Sprintf("true: make the data "+
					"disk automatic (%d GB from the next boot, the host only pays for what is written). Not together with "+
					"data_partition_gb.", avd.AutoDataPartitionGB)}},
				{"app_keepalive", false, map[string]any{"type": "boolean", "description": "Keep background apps from the next boot. By default, a third-party app is stopped after 60 continuous seconds in the background. Home, the active keyboard, system apps and Google services are exempt."}},
				{"sound", false, map[string]any{"type": "string", "enum": avd.SoundModes,
					"description": "Sound from the next boot: always = host sound and a guest sound card in every boot, " +
						"windowed or headless; window = only in a boot with the emulator window (a headless boot has no sound " +
						"card); off = no sound (the default). A boot with a sound card costs some CPU. The boolean of older " +
						"callers is still accepted: true = always, false = off."}},
			},
			func(ctx context.Context, b backend, a args, _ func(emu.Progress)) (any, error) {
				i, err := a.reqInt("index")
				if err != nil {
					return nil, err
				}
				var req emu.UpdateRequest
				if req.Title, err = a.optString("title"); err != nil {
					return nil, err
				}
				if req.MemoryMB, err = a.optInt("memory_mb"); err != nil {
					return nil, err
				}
				if req.CPU, err = a.optInt("cpu"); err != nil {
					return nil, err
				}
				if req.FPS, err = a.optInt("fps"); err != nil {
					return nil, err
				}
				if req.Resolution, err = a.optInt("resolution"); err != nil {
					return nil, err
				}
				if req.DPI, err = a.optInt("dpi"); err != nil {
					return nil, err
				}
				if req.Orientation, err = a.optString("orientation"); err != nil {
					return nil, err
				}
				if req.DataPartitionGB, err = a.optInt("data_partition_gb"); err != nil {
					return nil, err
				}
				auto, err := a.optBool("data_disk_auto")
				if err != nil {
					return nil, err
				}
				req.DataDiskAuto = auto != nil && *auto
				if req.AppKeepalive, err = a.optBool("app_keepalive"); err != nil {
					return nil, err
				}
				if req.Sound, err = avd.SoundModeJSON(a["sound"]); err != nil {
					return nil, err
				}
				if req.Title == nil && req.MemoryMB == nil && req.CPU == nil && req.FPS == nil && req.Resolution == nil && req.DPI == nil && req.Orientation == nil &&
					req.DataPartitionGB == nil && !req.DataDiskAuto && req.Sound == nil && req.AppKeepalive == nil {
					return nil, errs.New(errs.Usage, "没有要改的选项：title、memory_mb、cpu、fps、resolution、dpi、orientation、data_partition_gb、data_disk_auto、sound、app_keepalive 至少给一项")
				}
				return b.Update(ctx, i, req)
			})),

		func() *toolDef {
			t := finishing(newTool("delete_instance", "Delete instance",
				"Permanently delete a stopped instance together with its data disk: every installed game and all "+
					"game data in it are lost and cannot be recovered. confirm must be true. Fails while the "+
					"instance is running, starting or stopping (stop it with stop_instance first).",
				mutating(true, true), reflect.TypeFor[emu.DeleteResult](), []prop{
					indexProp(true),
					{"confirm", true, map[string]any{"type": "boolean", "const": true,
						"description": "Must be true: confirms that the instance and its game data are deleted."}},
				},
				func(ctx context.Context, b backend, a args, _ func(emu.Progress)) (any, error) {
					i, err := a.reqInt("index")
					if err != nil {
						return nil, err
					}
					confirm, err := a.optBool("confirm")
					if err != nil {
						return nil, err
					}
					if confirm == nil || !*confirm {
						return nil, errs.New(errs.Usage, "删除实例会把里面的游戏和数据一起删掉，无法恢复").
							WithAdvice("确认要删除时把 confirm 设为 true")
					}
					return b.Delete(ctx, i)
				}))
			// Claude Code asks the user before every call of a tool marked like this.
			t.Meta = map[string]any{"anthropic/requiresUserInteraction": true}
			return t
		}(),

		newTool("start_instance", "Start instance",
			fmt.Sprintf("Boot an instance (headless unless window=true) and wait until Android has booted and the "+
				"per-boot setup is done; usually 25-80 s, at most timeout_s (default %d) for Android to boot. A "+
				"running instance is adopted as it runs; window naming the other way fails with busy (no switch "+
				"while it runs: stop it first). Sends progress notifications with a progressToken. Cancelling or "+
				"reaching timeout_s only stops waiting: the emulator keeps booting, and calling start_instance "+
				"again before the deadline in the error's advice (launch + max(timeout_s, %d s) + %d min) finishes "+
				"that boot's setup, one-time steps included (first-boot setup, guest library fixes: Vulkan driver, "+
				"ARM translation layer). Mounting them restarts zygote (every app ends), so they are mounted only "+
				"while no app is in the foreground and no install_apk runs; otherwise setup_pending=true: call "+
				"again before the deadline, or the next boot mounts them.",
				int(emu.DefaultBootTimeout/time.Second), int(emu.DefaultBootTimeout/time.Second),
				int(emu.SetupMarkerGrace/time.Minute)),
			mutating(false, true), reflect.TypeFor[emu.StartResult](), []prop{
				indexProp(true),
				{"window", false, map[string]any{"type": "boolean",
					"description": "true: with the emulator window; false: headless. Omitted: a boot is headless and a " +
						"running instance is adopted either way."}},
				timeoutProp(emu.DefaultBootTimeout, "Seconds to wait for Android to finish booting; when they run "+
					"out the call fails with a timeout but the emulator keeps booting."),
				{"launch", false, map[string]any{"type": "string",
					"description": "App to open once the instance is booted and set up: a package name (its launcher " +
						"activity is opened) or <package>/<activity> (.Main or a full class name). Only letters, digits, " +
						"underscores and dots are accepted; a bad name fails before anything boots. An instance that is " +
						"running already just opens it, except that a package name alone that is in front already is not started " +
						"again. Waits up to 30 s for the app to be in front. The result's app says how it went (ok with " +
						"state launched = it had no process, resumed = it was in the background, already-running = it was in " +
						"front already; or code app_not_installed / app_launch_failed / timeout with message and advice); " +
						"the instance is up either way, so a failure to open the app is not a tool error."}},
			},
			func(ctx context.Context, b backend, a args, progress func(emu.Progress)) (any, error) {
				i, err := a.reqInt("index")
				if err != nil {
					return nil, err
				}
				opt := emu.StartOptions{Progress: progress}
				launch, err := a.optString("launch")
				if err != nil {
					return nil, err
				}
				if launch != nil {
					t, err := emu.ParseAppTarget(*launch)
					if err != nil {
						return nil, err
					}
					opt.Launch = &t
				}
				window, err := a.optBool("window")
				if err != nil {
					return nil, err
				}
				if window != nil {
					opt.Window, opt.Headless = *window, !*window
				}
				if opt.Timeout, err = a.timeout(); err != nil {
					return nil, err
				}
				return b.Start(ctx, i, opt)
			}),

		newTool("stop_instance", "Stop instance",
			"Shut an instance down safely: Android shutdown, falling back to sync and console kill; force=true "+
				"skips the Android shutdown but still syncs first. Always use this instead of killing emulator or "+
				"qemu processes: a kill without sync loses recently written game data. Stopping an offline "+
				"instance is not an error. A creating instance returns busy unless cancel_create=true, even with force=true. "+
				"Interrupting creation leaves it create_failed; retry with the CLI's create --resume. Takes up to about 30 s.",
			mutating(true, true), reflect.TypeFor[emu.StopResult](), []prop{
				indexProp(true),
				{"force", false, map[string]any{"type": "boolean", "default": false,
					"description": "Skip the Android shutdown: sync the guest disk, then kill the emulator."}},
				{"cancel_create", false, map[string]any{"type": "boolean", "default": false,
					"description": "Allow interrupting creation. Still shuts Android down normally unless force=true; the result marks interrupted_create."}},
			},
			func(ctx context.Context, b backend, a args, _ func(emu.Progress)) (any, error) {
				i, err := a.reqInt("index")
				if err != nil {
					return nil, err
				}
				force, err := a.optBool("force")
				if err != nil {
					return nil, err
				}
				cancelCreate, err := a.optBool("cancel_create")
				if err != nil {
					return nil, err
				}
				return b.Stop(ctx, i, emu.StopOptions{Force: force != nil && *force, CancelCreate: cancelCreate != nil && *cancelCreate})
			}),

		newTool("set_window_visible", "Show or hide window",
			"Show or hide the emulator window of an instance that was started with window=true. A headless "+
				"instance has no window (windows=0 in the result).",
			mutating(false, true), reflect.TypeFor[emu.WindowResult](), []prop{
				indexProp(true),
				{"visible", true, map[string]any{"type": "boolean", "description": "true shows, false hides."}},
			},
			func(ctx context.Context, b backend, a args, _ func(emu.Progress)) (any, error) {
				i, err := a.reqInt("index")
				if err != nil {
					return nil, err
				}
				visible, err := a.optBool("visible")
				if err != nil {
					return nil, err
				}
				if visible == nil {
					return nil, errs.New(errs.Usage, "缺少参数 visible")
				}
				return b.SetWindowVisible(ctx, i, *visible)
			}),

		newTool("shell", "Run guest shell command",
			"Run one shell command in the guest (adb shell) of a booted instance and return its exit code and "+
				"merged stdout / stderr. A non-zero exit code is a normal result, not a tool error. Do not power "+
				"off or reboot the guest with it; use stop_instance / start_instance.",
			mutating(true, false), reflect.TypeFor[emu.ShellResult](), []prop{
				indexProp(true),
				{"command", true, map[string]any{"type": "string", "minLength": 1,
					"description": "The shell command line, run by the guest's sh."}},
				timeoutProp(30*time.Second, "Seconds before the command is abandoned."),
			},
			func(ctx context.Context, b backend, a args, _ func(emu.Progress)) (any, error) {
				i, err := a.reqInt("index")
				if err != nil {
					return nil, err
				}
				command, err := a.optString("command")
				if err != nil {
					return nil, err
				}
				if command == nil || strings.TrimSpace(*command) == "" {
					return nil, errs.New(errs.InvalidArgument, "command 不能为空")
				}
				timeout, err := a.timeout()
				if err != nil {
					return nil, err
				}
				return b.Shell(ctx, i, *command, timeout)
			}),

		finishing(newTool("install_apk", "Install APK",
			"Install an APK on a booted instance with adb install -r (an installed app is replaced and keeps its "+
				"data). apk_path is an absolute path on the host; large game packages can take several minutes.",
			mutating(false, true), reflect.TypeFor[emu.InstallResult](), []prop{
				indexProp(true),
				{"apk_path", true, map[string]any{"type": "string", "minLength": 1,
					"description": `Absolute path of the .apk file on the host, e.g. D:\apk\game.apk.`}},
			},
			func(ctx context.Context, b backend, a args, _ func(emu.Progress)) (any, error) {
				i, err := a.reqInt("index")
				if err != nil {
					return nil, err
				}
				path, err := a.optString("apk_path")
				if err != nil {
					return nil, err
				}
				if path == nil || strings.TrimSpace(*path) == "" {
					return nil, errs.New(errs.InvalidArgument, "apk_path 不能为空")
				}
				// The server's working directory means nothing to the model, so relative paths are refused.
				if !filepath.IsAbs(*path) {
					return nil, errs.Newf(errs.InvalidArgument, "apk_path 必须是宿主机上的绝对路径: %s", *path)
				}
				return b.InstallAPK(ctx, i, *path)
			})),

		newTool("disk_info", "Get data disk size",
			"Report the size of an instance's data disk (the qcow2 overlay): virtual size, what it occupies on the "+
				"host, and, for a stopped instance, the guest data it really holds and the estimated saving of "+
				"compact_disk. A running instance only gets the host size (needs_shutdown=true): the allocated and "+
				"reclaimable figures need the instance offline and its start lock. During compaction or when locks are "+
				"unavailable, returns only readable header/host sizes and warnings. Unreadable sizes are omitted. "+
				"The offline check validates qcow2 metadata; it does not repair the image or check the guest filesystem.",
			readOnly(), reflect.TypeFor[emu.DiskInfoResult](), []prop{indexProp(true)},
			func(ctx context.Context, b backend, a args, _ func(emu.Progress)) (any, error) {
				i, err := a.reqInt("index")
				if err != nil {
					return nil, err
				}
				return b.DiskInfo(ctx, i)
			}),

		newTool("trim_disk", "Trim data disk",
			"Trigger one reclaim of the unused space in a running, booted instance's data disk (guest fstrim via "+
				"idle maintenance), so the host file can shrink as deleted game data is discarded. The instance "+
				"must be online and the emulator must support discard (an old emulator build without it fails "+
				"with unsupported). Success means the request returned, not that guest FITRIM finished or succeeded. "+
				"The 2-minute timeout bounds only the request. Safe to repeat. To shrink the file fully, stop "+
				"the instance and use compact_disk.",
			mutating(false, true), reflect.TypeFor[emu.DiskTrimResult](), []prop{indexProp(true)},
			func(ctx context.Context, b backend, a args, _ func(emu.Progress)) (any, error) {
				i, err := a.reqInt("index")
				if err != nil {
					return nil, err
				}
				return b.DiskTrim(ctx, i)
			}),

		finishing(newTool("compact_disk", "Compact data disk",
			"Rewrite a stopped instance's data disk so it keeps only the clusters still in use, then swap it in "+
				"(the original stays untouched until the final replace). The instance must be offline (stop it "+
				"with stop_instance first; a running one fails with busy) and must have no snapshots. Can take "+
				"a long time for a large or slow disk; cancellation remains available. Skips rewriting when the "+
				"estimated saving is below max(16 MiB, 1% of host usage), after validation and corruption checks. "+
				"Reports before/after host usage and on_disk_delta_bytes (after minus before; positive means growth). "+
				"freed_bytes stays nonnegative. Use disk_info first to estimate savings.",
			mutating(true, false), reflect.TypeFor[emu.DiskCompactResult](), []prop{indexProp(true)},
			func(ctx context.Context, b backend, a args, _ func(emu.Progress)) (any, error) {
				i, err := a.reqInt("index")
				if err != nil {
					return nil, err
				}
				return b.DiskCompact(ctx, i)
			})),

		newTool("get_app_proxy", "Get per-app proxy",
			"Get an instance's per-app proxy: whether it is on, the proxy (socks5:// or http://, as the guest reaches "+
				"it: 10.0.2.2 is the host) and the listed packages, which go through it while every other app goes "+
				"direct. While the instance runs, guest has the guest daemon's state (rules, whether the proxy "+
				"answers over TCP and UDP, which listed packages are installed). To see the installed packages, use "+
				"shell with pm list packages -3.",
			readOnly(), reflect.TypeFor[emu.AppProxyResult](), []prop{indexProp(true)},
			func(ctx context.Context, b backend, a args, _ func(emu.Progress)) (any, error) {
				i, err := a.reqInt("index")
				if err != nil {
					return nil, err
				}
				return b.AppProxy(ctx, i)
			}),

		finishing(newTool("set_app_proxy", "Set per-app proxy",
			"Change an instance's per-app proxy: the listed packages go through the proxy, every other app direct. "+
				"While the proxy is down the listed apps have no network (they never fall back to direct). A running "+
				"instance takes it at once (applied=now), a stopped one at its next boot through modavd "+
				"(applied=next_boot). server \"auto\" takes the host's proxy setting and probes its kind; the first "+
				"enabled=true without a server does the same. SOCKS5 (best a proxy program's mixed port) also carries "+
				"UDP; an HTTP proxy only TCP. Overseas games that sign in with Google also need com.google.android.gms "+
				"listed.",
			mutating(false, true), reflect.TypeFor[emu.AppProxyResult](), []prop{
				indexProp(true),
				{"enabled", false, map[string]any{"type": "boolean", "description": "Turn it on or off (off keeps " +
					"the server and the list)."}},
				{"server", false, map[string]any{"type": "string", "description": "socks5://IP:port or " +
					"http://IP:port; 127.0.0.1 / localhost are stored as the guest's 10.0.2.2; \"auto\": the host's " +
					"proxy setting. While off, omit server to keep the address or pass an empty string to clear it."}},
				{"apps", false, map[string]any{"type": "array", "items": map[string]any{"type": "string"},
					"maxItems": appproxy.MaxApps, "description": "The whole list of package names (replaces it)."}},
				{"add_apps", false, map[string]any{"type": "array", "items": map[string]any{"type": "string"},
					"description": "Package names to add to the list."}},
				{"remove_apps", false, map[string]any{"type": "array", "items": map[string]any{"type": "string"},
					"description": "Package names to remove from the list."}},
			},
			func(ctx context.Context, b backend, a args, _ func(emu.Progress)) (any, error) {
				i, err := a.reqInt("index")
				if err != nil {
					return nil, err
				}
				var c appproxy.Change
				if c.Enabled, err = a.optBool("enabled"); err != nil {
					return nil, err
				}
				if c.Server, err = a.optString("server"); err != nil {
					return nil, err
				}
				if c.Apps, err = a.optStrings("apps"); err != nil {
					return nil, err
				}
				add, err := a.optStrings("add_apps")
				if err != nil {
					return nil, err
				}
				remove, err := a.optStrings("remove_apps")
				if err != nil {
					return nil, err
				}
				if add != nil {
					c.Add = *add
				}
				if remove != nil {
					c.Remove = *remove
				}
				if c.Empty() {
					return nil, errs.New(errs.Usage, "没有要改的：enabled、server、apps、add_apps、remove_apps 至少给一项")
				}
				return b.SetAppProxy(ctx, i, c)
			})),
	}
}

// ---- arguments ---------------------------------------------------------------------------------------------------

// args are the tools/call arguments. JSON null counts as absent.
type args map[string]json.RawMessage

// checkArgs: unknown names (additionalProperties false) and missing required ones are usage errors.
func (t *toolDef) checkArgs(a args) error {
	var unknown []string
	for k := range a {
		if !slices.Contains(t.props, k) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		if len(t.props) == 0 {
			return errs.Newf(errs.Usage, "%s 不接受参数，收到了: %s", t.Name, strings.Join(unknown, ", "))
		}
		return errs.Newf(errs.Usage, "不认识的参数: %s（%s 只接受 %s）", strings.Join(unknown, ", "), t.Name,
			strings.Join(t.props, ", "))
	}
	for _, k := range t.required {
		if v, ok := a[k]; !ok || isNull(v) {
			return errs.Newf(errs.Usage, "缺少参数 %s", k)
		}
	}
	return nil
}

func (a args) optInt(name string) (*int, error) {
	raw, ok := a[name]
	if !ok || isNull(raw) {
		return nil, nil
	}
	raw = bytes.TrimSpace(raw)
	if c := raw[0]; c != '-' && (c < '0' || c > '9') {
		return nil, errs.Newf(errs.Usage, "参数 %s 必须是整数", name)
	}
	var n json.Number
	if json.Unmarshal(raw, &n) != nil {
		return nil, errs.Newf(errs.Usage, "参数 %s 必须是整数", name)
	}
	if i, err := n.Int64(); err == nil && i >= math.MinInt32 && i <= math.MaxInt32 {
		v := int(i)
		return &v, nil
	}
	// 4096.0 is still an integer in JSON Schema terms.
	f, err := n.Float64()
	if err != nil || f != math.Trunc(f) || f < math.MinInt32 || f > math.MaxInt32 {
		return nil, errs.Newf(errs.Usage, "参数 %s 必须是整数", name)
	}
	v := int(f)
	return &v, nil
}

func (a args) reqInt(name string) (int, error) {
	v, err := a.optInt(name)
	if err != nil {
		return 0, err
	}
	if v == nil {
		return 0, errs.Newf(errs.Usage, "缺少参数 %s", name)
	}
	return *v, nil
}

func (a args) optString(name string) (*string, error) {
	raw, ok := a[name]
	if !ok || isNull(raw) {
		return nil, nil
	}
	var s string
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte(`"`)) || json.Unmarshal(raw, &s) != nil {
		return nil, errs.Newf(errs.Usage, "参数 %s 必须是字符串", name)
	}
	return &s, nil
}

func (a args) optStrings(name string) (*[]string, error) {
	raw, ok := a[name]
	if !ok || isNull(raw) {
		return nil, nil
	}
	var s []string // [] decodes to an empty slice, not nil: "clear the list" stays apart from "absent"
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte(`[`)) || json.Unmarshal(raw, &s) != nil {
		return nil, errs.Newf(errs.Usage, "参数 %s 必须是字符串数组", name)
	}
	return &s, nil
}

func (a args) optBool(name string) (*bool, error) {
	raw, ok := a[name]
	if !ok || isNull(raw) {
		return nil, nil
	}
	switch string(bytes.TrimSpace(raw)) {
	case "true":
		return ptr(true), nil
	case "false":
		return ptr(false), nil
	}
	return nil, errs.Newf(errs.Usage, "参数 %s 必须是 true 或 false", name)
}

// timeout is timeout_s as a duration; 0 (absent) lets the manager use its default.
func (a args) timeout() (time.Duration, error) {
	s, err := a.optInt("timeout_s")
	if err != nil || s == nil {
		return 0, err
	}
	if *s < 1 || *s > maxTimeoutS {
		return 0, errs.Newf(errs.InvalidArgument, "timeout_s 必须在 1 到 %d 秒之间", maxTimeoutS)
	}
	return time.Duration(*s) * time.Second, nil
}

// ---- output schemas ----------------------------------------------------------------------------------------------

// schemaOf derives the JSON Schema of what encoding/json writes for t, so the output schemas follow the emu result
// types as fields are added. Fields without omitempty are required; slices, maps and pointers may be null. No
// additionalProperties: new fields must not break clients that validate structuredContent.
func schemaOf(t reflect.Type) map[string]any {
	switch t.Kind() {
	case reflect.Pointer:
		s := schemaOf(t.Elem())
		nullable(s)
		return s
	case reflect.Struct:
		props := map[string]any{}
		var required []string
		structFields(t, props, &required)
		s := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			s["required"] = required
		}
		return s
	case reflect.Slice, reflect.Array:
		return map[string]any{"type": []string{"array", "null"}, "items": schemaOf(t.Elem())}
	case reflect.Map:
		return map[string]any{"type": []string{"object", "null"}}
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	}
	return map[string]any{} // interface: anything
}

func structFields(t reflect.Type, props map[string]any, required *[]string) {
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" && f.Type.Kind() == reflect.Struct {
			structFields(f.Type, props, required) // embedded fields are promoted, like encoding/json does
			continue
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		props[name] = schemaOf(f.Type)
		optional := false
		for _, o := range strings.Split(opts, ",") {
			if o == "omitempty" || o == "omitzero" {
				optional = true
			}
		}
		if !optional {
			*required = append(*required, name)
		}
	}
}

func nullable(s map[string]any) {
	switch typ := s["type"].(type) {
	case string:
		s["type"] = []string{typ, "null"}
	case []string:
		if !slices.Contains(typ, "null") {
			s["type"] = append(typ, "null")
		}
	}
}
