# Linux x64 (experimental)

[简体中文](../zh/linux.md) | **English** · [Back to README](../../README.en.md) · [Documentation](README.md)

Linux x64 supports only the Android 17 Next engine (`next`). You can build and run the CLI (including MCP) and the desktop manager independently.

Choose a [manager release](https://github.com/ModAVD/ModAVDManager/releases) with a `linux-x64.zip` attachment, verify it against the same release's `SHA256SUMS.txt` and unpack it. Start with `./modavd-gui --root <existing-root>`, or check the setup with `./modavd --root <existing-root> check`. The desktop executable also accepts `--browser`, but both modes need the GTK 3 and WebKitGTK 4.1 runtime libraries. Use the CLI if they are missing. The ZIP does not include the SDK, engine, image or Fishtank. A manual SDK has no package version: the home page does not substitute the SDK or Preview engine build, and Linux does not check for or install package updates.

> [!WARNING]
> **Keep existing instances when upgrading.** Shut them down with the previous manager and back up their data. Preview uses `userdata.img` and cannot directly boot older instances with `userdata-qemu.img` or its overlay. Create a new Next instance. The manager leaves old disks in place without converting or deleting them.

## Requirements

| Purpose | Requirement |
| --- | --- |
| Building | Go `1.26.5` or later (see the `toolchain` line in `go.mod`) |
| GTK desktop manager (`gui` only) | C compiler, `pkg-config`, GTK 3 (`gtk+-3.0`) and WebKitGTK 4.1 (`webkit2gtk-4.1`) development files |
| Running instances | Readable `/proc`, KVM access (`/dev/kvm`) for the current user, and sufficient free disk space |
| Force termination | Kernel support for `pidfd_open` and `pidfd_send_signal` (Linux 5.3+ and permitted by system policy) |

> [!WARNING]
> If `pidfd_open` or `pidfd_send_signal` is unavailable, the manager refuses to force-terminate processes rather than signaling a bare numeric PID.

## Building

Use `build.sh` in the repository root. Outputs default to `out/linux-x64` (override with `OUT_DIR`):

```sh
./build.sh          # build both cli and gui
./build.sh cli      # CGO_ENABLED=0 -> out/linux-x64/modavd (no GUI deps)
./build.sh gui      # CGO_ENABLED=1 -tags gtk3 -> out/linux-x64/modavd-gui
./build.sh browser  # CGO_ENABLED=0 -> out/linux-x64/modavd-gui-browser
```

- **Desktop build (`modavd-gui`)**: Uses the `gtk3` build tag with Wails v3 and system window decorations, reusing the standard manager web UI.
- **Browser build (`modavd-gui-browser`)**: For hosts without GTK development libraries. Running `go build ./cmd/modavd-gui` directly also produces a browser-mode binary.
- **CLI (`modavd`)**: Pure Go (`CGO_ENABLED=0`) build that includes `modavd mcp`.

## Preparing the root folder and SDK

1. Create a **separate, existing, writable** root directory.
2. Place the following official components under `<root>/sdk/`, or point `sdkRoot` in `mas-avd.json` to an existing SDK directory:
   - Linux Emulator `37.3.10`
   - `platform-tools`
   - Android 17 (API 37) Google Play `x86_64` system image in `system-images/android-37.0/google_apis_playstore/x86_64/`

Linux Next also requires the official Linux x64 Android Emulator Preview 37.1.11 (SDK package `emulators;17204250`, QEMU 11.0.2). Copy the entire contents of the preview archive's `emulator/` directory into `sdk/emulator/engine-next/`, preserving the directory structure and executable permissions. Use the same layout under `sdkRoot` for an external SDK. The manager launches only Preview. The regular SDK supplies dependencies such as `qemu-img`.

```text
sdk/emulator/
├── emulator
├── qemu-img
├── source.properties
└── engine-next/
    ├── emulator
    ├── emulator-check
    ├── source.properties
    ├── bin/qemu-system-x86_64
    └── …
```

Prepare the SDK manually on Linux. Use `components status` to check it; automatic downloads via `components fetch` are not available.

## Command line and MCP

Run these commands in the extracted directory or `out/linux-x64/`. Set `ROOT` to your actual root folder. The example assumes the new instance has index `0`.

```sh
ROOT="/path/to/ModAVD"
./modavd --root "$ROOT" check
./modavd --root "$ROOT" create
./modavd --root "$ROOT" list
./modavd --root "$ROOT" start 0 --headless
./modavd --root "$ROOT" status 0
./modavd --root "$ROOT" stop 0
```

- **ADB behavior**: Uses the root's private ADB server by default and does **not** register instances with port `5037` unless `mas-avd.json` explicitly sets `"shareDefaultAdbServer": true`.
- **Vulkan check**: `check` reports Vulkan as untested (non-blocking) on Linux rather than running the Windows `vulkan-1.dll` probe. Inspect the emulator log to confirm the active renderer.
- **MCP server**: Run `./modavd mcp --root "$ROOT"`. See [MCP server](mcp.md) for client configuration.

See the [CLI reference](cli.md) for all commands and options.

## Desktop and browser

Launch the desktop manager:

```sh
./modavd-gui --root "$ROOT"
```

| Mode / flag | Behavior |
| --- | --- |
| Default (with `DISPLAY` or `WAYLAND_DISPLAY`) | The GTK build opens a native desktop window via a dedicated `__ui-window` child process (neither the main manager nor the CLI runs a GTK event loop). Relaunching asks the child over a private pipe to focus the existing window. |
| Window child fails or exits abnormally | Falls back to a private local login file opened via `xdg-open` in the default browser. |
| `--browser` | Skips the GTK window and opens the local login file in the default browser. |
| `--no-window` | Suppresses opening any window or browser and prints the local login file URI. |
| Neither `DISPLAY` nor `WAYLAND_DISPLAY` set | Treated as headless: prints only the local login file URI, and starting an instance from the web page automatically selects headless mode. |

> [!CAUTION]
> Browser-mode state and the login file live under `${XDG_CACHE_HOME:-$HOME/.cache}/ModAVD`, which must be owned by the current user with mode `0700`. Do not share the login file; it contains the session token and is deleted on exit.

## Instance windows and graphics

Linux Next launches Preview with `-no-window -no-qt`. To open an instance window from the manager or with `start 0 --window`, install Linux Fishtank and its bundled files including `lib64/` under `<root>/ui/fishtank/`. The `fishtank` file must be executable and X11 or XWayland must be available. A windowed start reports an error if the component is missing. You can still create instances and use `start 0 --headless`. If the instance is already running, `start 0 --window` opens or reuses its separate window. Run `info 0` to see the engine and window process IDs.

To edit key mappings in the window, install the CLI from this build as `<root>/modavd` and keep it executable. Open the target app, press F10 or click the keyboard button in the title bar, add a control and choose Save and enable. Fishtank calls the manager to save the instance's `modavd-keymap.json`. Use `keymap get 0` to verify the result.

A target above 60 Hz, such as `set 0 --fps 144`, sets both the minimum and peak Android refresh rates at the next cold boot. Returning to 60 Hz or lower restores the original settings at the next cold boot unless you or an app changed them.

Older backups contain only the original settings. On the first upgrade, the manager also recognizes matching minimum and peak rates in the old format (a supported integer above 60 Hz written as `144.0`, for example). It treats manually set values in that same format as its own on this upgrade. It preserves other changes.

Reopening a window does not apply pending changes. Actual frame rates depend on the app and hardware.

With the instance off, set `hw.gpu.mode=host` (default) or `hw.gpu.mode=software` in its `config.ini`. Both windowed and headless launches use this setting. Run `info 0` after a cold boot to check the detected renderer.

See the [CLI reference](cli.md#start) for starting a game and waiting for it to exit with `modavd start <i> --window --launch <package> --wait`.

## Device profiles and ARM64 translation

The full Linux x64 package includes Digitalis and KernelSU in `ui/flutter/data/engine-next/`. Once the Android SDK and image above are ready, the manager can use both components, even with an external `sdkRoot`. Package updates replace them together and preserve your SDK files. KernelSU runs inside Android and **gives the guest ADB shell root access**. Apps receive no grant by default. To disable it, set `next_kernelsu = "off"` under `[guest]` in the instance's `modavd.toml` and cold boot.

Recent Intel processors (12th-generation Core, for example) have IBT (Indirect Branch Tracking) protection, and since Linux 6.18 KVM passes it on to the Android guest. With the current KernelSU module this crashes the guest kernel, and Android restarts in a loop ([ModAVD#1045](https://github.com/ModAVD/ModAVD/issues/1045)). The manager asks KVM before each start. On such a computer, instances with `next_kernelsu` omitted or set to `"auto"` start without KernelSU and use the Google translator, with a notice. Instances set to `"on"` still load it, with a warning, and the start fails at once if the kernel keeps crashing. Once the module is replaced with a fixed one, the default setting loads KernelSU again.

For a standalone manager, FlutterUI preview or older package without these files, place `ksuinit`, `ksud` and `kernelsu.ko` in `emulator/engine-next/kernelsu/3.3.2/android16-6.12/` in your SDK. Translation and device profiles work without `manager.apk`. Linux Next uses the system model by default. Experimental device profiles require a Play image, a matching kernel and verified KernelSU files.

Back up the instance and explicitly set `next_kernelsu = "on"` under `[guest]` in its `modavd.toml`, then choose a preset. A preset changes the reported Android manufacturer, brand and model. It cannot change hardware or guarantee higher frame rates.

You can set CPU and GPU names without choosing a device. Enter them in the device panel or fill in the selected model’s suggested names and edit them. Switching models keeps your edits. Clear a field and cold boot to restore the image default. These names affect Android Build SoC fields and ANGLE OpenGL ES queries across the instance, not clocks, thermal controls or Vulkan devices. Apps may change graphics quality or render incorrectly. Avoid private information: names appear in the configuration and launch arguments. A custom GPU vendor or renderer pauses renderer detection. Clear both and cold boot to recheck changed graphics settings.

Android 17 x86_64 Google Play instances prefer [Digitalis](#digitalis) for ARM64 translation by default. Auto falls back to the stock Google translator when Digitalis is unavailable.

On Linux Next with an Android 17 x86_64 Play image, Arknights may freeze at the splash screen. If the log shows a segmentation fault in `solist_get_head` in `linker64` on `pool-3-thread-1`, try setting `next_kernelsu = "on"` and `next_linker_alias = true` in the same section. Symbol aliases are off by default and use the KernelSU files above. You can use them without a device preset or Digitalis. On cold boot, the instance mounts its own copy of `linker64` with legacy symbol aliases. The shared system image and game files stay unchanged. Set `next_linker_alias = false` and cold boot to restore the stock `linker64` while keeping the device preset and Digitalis active.

Installing a device preset, custom names, Digitalis and symbol aliases together for the first time takes just one extra automatic cold boot. Any of these features gives root access to the guest ADB shell. Apps have no grant by default. Games may restrict this environment. Setting `next_kernelsu = "off"` and cold booting restores the original boot image and leaves installed guest files in place.

### Digitalis

The default `auto` setting loads KernelSU for verified [Digitalis](https://github.com/ModAVD/ModAVDDigitalis) without requiring a device preset. The manager does not download components at startup. Auto requires a match with the Digitalis entry in the package manifest. If there is no manifest or no such entry, Auto accepts only the official v1.2.5 release.

Start at step 3 if your package includes these components. If you also installed Digitalis manually, Auto prefers the bundled version. Explicit `"digitalis"` prefers the copy in your SDK.

1. Shut down the instance, back it up and put the KernelSU files in place as described above.
2. Download the ZIP and `SHA256SUMS.txt` of the same version from the [ModAVDDigitalis v1.2.5 release](https://github.com/ModAVD/ModAVDDigitalis/releases/tag/v1.2.5) into an empty directory. Verify and unpack them there. `ROOT` is your actual root. If the SDK is not in its `sdk/` directory, use the actual path. When changing versions, delete the old `digitalis` directory first.

   ```sh
   component="$ROOT/sdk/emulator/engine-next/digitalis"
   sha256sum -c SHA256SUMS.txt &&
     unzip modavd-digitalis-*.zip -d "$component" &&
     (cd "$component" && sha256sum -c SHA256SUMS)
   ```

3. Under `[guest]` in the instance's `modavd.toml`, omit both `next_kernelsu` and `next_translator` or set them to `"auto"`. Cold boot to check each file. On first install or after a component change, the manager cold boots once more and verifies the library and ARM64 runner in `zygote64`.
4. If files are missing or fail verification, Auto starts directly with Google. If installation or verification in the guest fails, the manager cold boots once more with Google. This fallback applies to the current start only. The next cold boot checks the components again.

Set `next_translator = "google"` for stock translation. Set `next_kernelsu = "off"` to disable KernelSU and Digitalis together. Explicitly setting `next_translator = "digitalis"` allows a custom build that passes the per-file checks, with a warning at startup. A broken or inactive component then causes an error. Changes take effect on the next cold boot.

## Limitations

- The manager and emulator use separate windows.
- No official Linux x64 full package or online component fetching (`components fetch`) is available yet.
- The execution bridge, app root grants, guest library patches, cloning and offline disk tools are unavailable.
- `report-config` and `collect-info` are not available yet.
- Linux Vulkan probing is not implemented; check the emulator log for renderer details.
- Most host scheduling and guest optimization switches target Windows; see [Advanced settings](advanced.md).
