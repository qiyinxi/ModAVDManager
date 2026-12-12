package report

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"modavd/internal/buildinfo"
	"modavd/internal/jsonord"
	"modavd/internal/root"
	"modavd/internal/testutil"
)

// The outputs compared line by line with what report-config.ps1 and collect-info.ps1 print for the same scenario
// (testdata/golden, written by testdata/gen_golden.ps1 from the scripts themselves). Bridge classification lines
// now name the actual numbered instance; the original archive entries remain unchanged.

// testTempDir is a fresh directory, removed afterwards: under $MODAVD_TEST_TMP\report when that is set, otherwise
// the default OS temporary directory. Its 8.3 short names are expanded (%TEMP% is an 8.3 short name on GitHub's runners), as the
// scripts' [IO.Path]::GetFullPath expands them in the paths they print.
func testTempDir(t *testing.T) string {
	t.Helper()
	env := os.Getenv("MODAVD_TEST_TMP")
	if env == "" {
		return longPath(testutil.TempDir(t))
	}
	base := filepath.Join(env, "report")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	return longPath(testutil.MkdirTemp(t, base, tempDirName(t.Name())+"-"))
}

// tempDirName: a test name usable as a Windows directory name (subtests may name "quoted" or key: value cases).
func tempDirName(name string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, name)
}

func goldenPath(scenario string, parts ...string) string {
	return filepath.Join(append([]string{"testdata", "golden", scenario}, parts...)...)
}

var stampLine = regexp.MustCompile(`生成时间：\S+ \S+ ([+-])(\d\d):(\d\d)`)

// useGoldenZone makes time.Local the UTC offset the golden files were written in (their 生成时间 line), so that the
// wall-clock times of the scenario print the same here.
func useGoldenZone(t *testing.T, scenario string) {
	t.Helper()
	b, err := os.ReadFile(goldenPath(scenario, "collect", "summary.txt"))
	if err != nil {
		t.Fatal(err)
	}
	m := stampLine.FindStringSubmatch(string(b))
	if m == nil {
		t.Fatal("no 生成时间 line in the golden summary")
	}
	h, _ := strconv.Atoi(m[2])
	mi, _ := strconv.Atoi(m[3])
	off := h*3600 + mi*60
	if m[1] == "-" {
		off = -off
	}
	old := time.Local
	time.Local = time.FixedZone("golden", off)
	t.Cleanup(func() { time.Local = old })
}

// setLimits lowers the size limits as gen_golden.ps1 does for the scenario.
func setLimits(t *testing.T, sc *scenario) {
	t.Helper()
	if sc.Limits == nil {
		return
	}
	a, b, c := logCapBytes, masLogTailBytes, dumpMaxBytes
	logCapBytes, masLogTailBytes, dumpMaxBytes = sc.Limits.LogCap, sc.Limits.MasTail, sc.Limits.DumpMax
	t.Cleanup(func() { logCapBytes, masLogTailBytes, dumpMaxBytes = a, b, c })
}

// Derived scenarios store only changed generated text. The generator verifies byte equality before omitting a file.
func goldenSource(t *testing.T, name string, parts ...string) string {
	t.Helper()
	p := goldenPath(name, parts...)
	if _, err := os.Stat(p); err == nil {
		return p
	}
	b, err := os.ReadFile("testdata/scenarios.json")
	if err != nil {
		t.Fatal(err)
	}
	var scenarios map[string]json.RawMessage
	if err := json.Unmarshal(b, &scenarios); err != nil {
		t.Fatal(err)
	}
	var sc struct{ Extends string }
	if err := json.Unmarshal(scenarios[name], &sc); err != nil {
		t.Fatal(err)
	}
	if sc.Extends == "" {
		t.Fatalf("no golden for %s", p)
	}
	return goldenSource(t, sc.Extends, parts...)
}

// golden reads a golden file with its placeholders filled in for f; bom says the script wrote a UTF-8 BOM.
func (f *fixture) golden(t *testing.T, scenario string, parts ...string) (text string, bom bool) {
	t.Helper()
	b, err := os.ReadFile(goldenSource(t, scenario, parts...))
	if err != nil {
		t.Fatal(err)
	}
	text = string(b)
	text, bom = strings.CutPrefix(text, "{{BOM}}")
	text = strings.ReplaceAll(text, "{{BASE}}", f.base)
	text = strings.ReplaceAll(text, "{{DRIVE}}", filepath.VolumeName(f.base)[:1])
	text = strings.ReplaceAll(text, "{{ADBPORT}}", strconv.Itoa(f.adbPort))
	return text, bom
}

func lines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// compareLines reports every line that differs (want is the script's).
func compareLines(t *testing.T, what string, got, want []string) {
	t.Helper()
	n := max(len(got), len(want))
	bad := 0
	for i := 0; i < n; i++ {
		var g, w string
		if i < len(got) {
			g = got[i]
		}
		if i < len(want) {
			w = want[i]
		}
		if g != w {
			if bad++; bad <= 15 {
				t.Errorf("%s line %d:\n  got  %q\n  want %q", what, i+1, g, w)
			}
		}
	}
	if len(got) != len(want) {
		t.Errorf("%s: %d lines, the script %d", what, len(got), len(want))
	}
}

// scriptPrivacyHead is the first line of collect-info.ps1's $PrivacyNote, which PrivacyNote says differently.
const scriptPrivacyHead = "隐私提示：问题包只保存在本机，脚本不会上传。"

// modavdPrivacyHead is PrivacyNote's first line.
func modavdPrivacyHead() string {
	head, _, _ := strings.Cut(PrivacyNote, "\r\n")
	return head
}

// reworded: what the scripts said that modavd says differently on purpose, applied in order to the scripts' lines:
// what they said as if every user had AUTO-MAS (many use ModAVD without it), and the old Chinese name for ModAVD
// (it is ModAVD in every language).
var reworded = []struct{ script, modavd string }{
	{"提示：没找到 AUTO-MAS 安装目录，反馈时请附上 AUTO-MAS 的 debug 文件夹里的日志。", "提示：" + MasMissingNote},
	{"没找到 AUTO-MAS 安装目录，反馈时请附上 AUTO-MAS 的 debug 文件夹里的日志", "没找到 AUTO-MAS 安装目录（不用 AUTO-MAS 的不用管）"},
	{"（多半是 AUTO-MAS 以管理员运行）", "（多半是模拟器以管理员身份运行）"},
	{"实例配置、AUTO-MAS 日志（mas 文件夹）；", "实例配置；找到 AUTO-MAS 时还有它的日志（mas 文件夹）；"},
	{"在 AUTO-MAS 里开着实例时再双击运行一次", "开着实例时再生成一次"},
	{"再把最后三行补上就行。", "再把最后两行补上就行。"},
	{"魔改AVD问题信息-", "ModAVD-问题信息-"},
	{"魔改 AVD", "ModAVD"},
}

// modavdLine is what modavd writes on purpose instead of a line of collect-info.ps1's summary.txt:
//   - the PowerShell that ran the script: modavd's version and Go version;
//   - the adb.exe the live section runs: modavd speaks the adb host protocol itself (no adb.exe, never a server of
//     its own), to the server that listens on the port;
//   - the first line of the privacy note: who does not upload is the manager or the CLI, not a script;
//   - reworded.
func (f *fixture) modavdLine(line string) string {
	if line == "PowerShell：{{PSVERSION}}" {
		return "modavd：" + buildinfo.Version + "（" + runtime.Version() + "）"
	}
	if line == scriptPrivacyHead {
		return modavdPrivacyHead()
	}
	for _, r := range reworded {
		line = strings.Replace(line, r.script, r.modavd, 1)
	}
	if strings.HasPrefix(line, "adb：") && strings.Contains(line, "  -P "+strconv.Itoa(f.adbPort)+"（") {
		var pid uint32
		for _, l := range f.sc.Listeners {
			if string(l.LocalPort) == strconv.Itoa(f.adbPort) {
				pid = l.OwningProcess
			}
		}
		return fmt.Sprintf("adb：按 adb 主机协议直接连 -P %d（pid %d 的 adb server；不调用 adb.exe，不会起 server）", f.adbPort, pid)
	}
	return line
}

// crashSource is the file the zip entry crash/<db>/<name> was copied from: <name> anywhere under <db> in one of the
// two crash folders (%LOCALAPPDATA%\Temp\AndroidEmulator, %TEMP%\AndroidEmulator); "" when there is none.
func (f *fixture) crashSource(entry string) string {
	db, name, _ := strings.Cut(strings.TrimPrefix(entry, "crash/"), "/")
	var dirs []string
	if v := f.env["LOCALAPPDATA"]; v != "" {
		dirs = append(dirs, filepath.Join(v, "Temp"))
	}
	if v := f.env["TEMP"]; v != "" {
		dirs = append(dirs, v)
	}
	for _, dir := range dirs {
		found := ""
		filepath.WalkDir(filepath.Join(dir, "AndroidEmulator", db), func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.EqualFold(d.Name(), name) {
				found = p
				return filepath.SkipAll
			}
			return nil
		})
		if found != "" {
			return found
		}
	}
	return ""
}

func containsLine(ls []string, s string) bool {
	for _, l := range ls {
		if l == s {
			return true
		}
	}
	return false
}

func readZip(t *testing.T, path string) (names []string, files map[string][]byte) {
	t.Helper()
	z, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	files = map[string][]byte{}
	for _, e := range z.File {
		r, err := e.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, e.Name)
		files[e.Name] = b
	}
	return names, files
}

func runCollect(t *testing.T, f *fixture) (*CollectResult, []string, map[string][]byte) {
	t.Helper()
	res, err := collect(context.Background(), f.root, f.host, CollectOptions{
		OutDir: filepath.Join(f.base, "out"), StageDir: filepath.Join(f.base, "stage"), NoExplorer: true,
		now: func() time.Time { return f.now }, getenv: f.getenv, pid: 4321,
	})
	if err != nil {
		t.Fatal(err)
	}
	names, files := readZip(t, res.ZipPath)
	return res, names, files
}

// shortname: %TEMP% is %LOCALAPPDATA%\Temp by an 8.3 short name; the script finds its crash dumps once, by the long
// name.
func TestCollectMatchesScript(t *testing.T) {
	for _, name := range collectScenarios(t) {
		t.Run(name, func(t *testing.T) {
			useGoldenZone(t, name)
			f := newFixture(t, name, testTempDir(t), "")
			setLimits(t, f.sc)
			guardDials(t, f.adbPort)
			res, names, files := runCollect(t, f)

			want, _ := f.golden(t, name, "collect-entries.txt")
			var scriptNames []string
			for _, n := range names {
				if !goOnlyEntry(n) {
					scriptNames = append(scriptNames, n)
				}
			}
			compareLines(t, "zip entries", scriptNames, lines(want))

			// summary.txt: the script's lines, but for modavdLine's
			wantSummary, bom := f.golden(t, name, "collect", "summary.txt")
			got := string(files["summary.txt"])
			if gotBOM := strings.HasPrefix(got, "\ufeff"); gotBOM != bom {
				t.Errorf("summary.txt BOM %v, the script %v", gotBOM, bom)
			}
			var wantLines []string
			for _, l := range lines(wantSummary) {
				wantLines = append(wantLines, f.modavdLine(l))
			}
			// ModAVD adds a diagnostic state line for each canonical instance.
			var scriptLines []string
			var stateLines []string
			for _, line := range withoutGoOnly(lines(strings.TrimPrefix(got, "\ufeff"))) {
				if goOnlyLine(line) {
					continue
				}
				if strings.HasSuffix(line, "：诊断模式 关") {
					stateLines = append(stateLines, line)
					continue
				}
				scriptLines = append(scriptLines, line)
			}
			entries, err := os.ReadDir(filepath.Join(f.root, "avd"))
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			var expectedStates []string
			for _, e := range entries {
				if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".ini") {
					continue
				}
				name := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
				if _, ok := diagnosticIndex(name); ok {
					expectedStates = append(expectedStates, name+"：诊断模式 关")
				}
			}
			sort.Strings(stateLines)
			sort.Strings(expectedStates)
			compareLines(t, "diagnostic state", stateLines, expectedStates)
			compareLines(t, "summary.txt", scriptLines, wantLines)
			if !strings.HasSuffix(got, "\r\n") || strings.Contains(strings.ReplaceAll(got, "\r\n", ""), "\n") {
				t.Error("summary.txt lines do not all end with CRLF")
			}

			// Compare every generated text entry, including unchanged references inherited from a base scenario.
			for _, entry := range names {
				if goOnlyEntry(entry) || !(strings.HasSuffix(entry, "_files.txt") || strings.HasPrefix(entry, "live/") && strings.HasSuffix(entry, ".txt")) {
					continue
				}
				want, bom := f.golden(t, name, "collect", filepath.FromSlash(entry))
				got := files[entry]
				if bom {
					want = "\ufeff" + want
				}
				if string(got) != want {
					t.Errorf("%s:\n got  %q\n want %q", entry, got, want)
				}
			}

			// copies: byte for byte, AUTO-MAS logs only their tail, the screenshot as the device sent it
			for entry, b := range files {
				var src string
				switch {
				case strings.HasPrefix(entry, "logs/"), strings.HasPrefix(entry, "avd/") && !strings.HasSuffix(entry, "_files.txt"):
					src = filepath.Join(f.root, filepath.FromSlash(entry))
				case entry == root.MetadataFile:
					src = filepath.Join(f.root, entry)
				case strings.HasPrefix(entry, "mas/"):
					src = filepath.Join(f.base, "mas", "debug", strings.TrimPrefix(entry, "mas/"))
				case strings.HasPrefix(entry, "crash/"):
					if src = f.crashSource(entry); src == "" {
						t.Errorf("%s: no such dump in the scenario's crash folders", entry)
						continue
					}
				default:
					continue
				}
				want, err := os.ReadFile(src)
				if err != nil {
					t.Errorf("%s: %v", entry, err)
					continue
				}
				if entry == root.MetadataFile {
					// the report writes the parsed file back out, not the bytes it read
					v, err := jsonord.Parse(want)
					if err != nil {
						t.Errorf("%s: %v", entry, err)
						continue
					}
					want = v.MarshalPython()
				}
				if f.sc.Limits != nil && int64(len(want)) > f.sc.Limits.MasTail && strings.HasPrefix(entry, "mas/") {
					want = want[int64(len(want))-f.sc.Limits.MasTail:]
				}
				if !bytes.Equal(b, want) {
					t.Errorf("%s is not a copy of %s", entry, src)
				}
			}
			if png, ok := files["live/screen-mas_1.png"]; ok {
				want, _ := base64.StdEncoding.DecodeString(f.sc.Adb.Serials["emulator-20010"].Exec["screencap -p"].B64)
				if !bytes.Equal(png, want) {
					t.Error("live/screen-mas_1.png is not the device's screenshot")
				}
			}

			// the end of the console output: zip path, the privacy note word for word but for modavdLine's
			console, _ := f.golden(t, name, "collect-console.txt")
			var consoleLines []string
			for _, l := range lines(console) {
				consoleLines = append(consoleLines, f.modavdLine(l))
			}
			if !containsLine(consoleLines, "文件："+res.ZipPath) {
				t.Errorf("zip %s, the script printed:\n%s", res.ZipPath, console)
			}
			if !strings.Contains(strings.Join(consoleLines, "\r\n"), PrivacyNote) || res.PrivacyNote != PrivacyNote {
				t.Error("the privacy note is not the one collect-info.ps1 prints, but for modavdLine's")
			}
			if strings.Contains(PrivacyNote, "脚本") || !strings.HasPrefix(PrivacyNote, "隐私提示：问题包只保存在本机，") {
				t.Errorf("privacy note head %q", modavdPrivacyHead())
			}
			if exists(res.Stage) || res.StageKept {
				t.Errorf("stage %s left behind", res.Stage)
			}
			for _, p := range f.host.programs() {
				if strings.EqualFold(filepath.Base(p), "adb.exe") {
					t.Errorf("started %s", p)
				}
			}
		})
	}
}

// goOnlySections are the summary sections collect-info.ps1 does not have (extra.go).
var goOnlySections = map[string]bool{sectionManagerLogs: true, sectionAdbProcesses: true, sectionPortExcluded: true,
	sectionFrameRate: true, sectionCoreClasses: true, sectionBootMemory: true, sectionArknights: true}

// goOnlyLiveTag is the live command every running instance gets that collect-info.ps1 ran only for diagnostics
// (ModAVD/ModAVD#89): its line in the live section and its live/<instance>-dmesg.txt are modavd's own.
const goOnlyLiveTag = "dmesg"

// kernelLogLine is emulatorLogs' line about the kernel logs saved before shutdown (kernelLogs), which the script
// never had.
var kernelLogLine = regexp.MustCompile(`^\S+：关机前的内核日志`)

// goOnlyLine: a summary line modavd writes in a section the script has, with nothing in the script's output for it.
func goOnlyLine(line string) bool {
	return strings.HasPrefix(line, "  "+goOnlyLiveTag+"：") || kernelLogLine.MatchString(line)
}

// withoutGoOnly drops goOnlySections from summary lines: each with the empty line before its header and its lines.
func withoutGoOnly(ls []string) []string {
	var out []string
	skip := false
	for i, l := range ls {
		if l == "" && i+1 < len(ls) && strings.HasPrefix(ls[i+1], "== ") && strings.HasSuffix(ls[i+1], " ==") {
			skip = goOnlySections[strings.TrimSuffix(strings.TrimPrefix(ls[i+1], "== "), " ==")]
		}
		if !skip {
			out = append(out, l)
		}
	}
	return out
}

// goOnlyEntry: a file of goOnlySections (the manager's logs, the adb server log).
func goOnlyEntry(name string) bool {
	for _, f := range managerLogs {
		if strings.EqualFold(name, "logs/"+f.name) {
			return true
		}
	}
	return strings.HasPrefix(name, "adb/") || strings.HasPrefix(name, "fps/") ||
		strings.HasPrefix(name, "live/") && strings.HasSuffix(name, "-"+goOnlyLiveTag+".txt")
}

func TestReportConfigMatchesScript(t *testing.T) {
	for _, name := range []string{"full", "bare", "shortname"} {
		t.Run(name, func(t *testing.T) {
			useGoldenZone(t, name)
			f := newFixture(t, name, testTempDir(t), "")
			dialed := guardDials(t, f.adbPort)
			var copied []string
			r := &root.Root{Dir: f.root}
			res, err := BuildConfig(context.Background(), r, ConfigOptions{Host: f.host, clipboard: func(s string) error {
				copied = append(copied, s)
				return failIf(f.sc.ClipboardErr)
			}})
			if err != nil {
				t.Fatal(err)
			}
			// the script prints a blank line, the lines, a blank line and what happened to the clipboard
			want, _ := f.golden(t, name, "report-config.txt")
			var wl []string
			for _, l := range lines(want) {
				// the script asked for the AUTO-MAS version and the scripts on two lines; modavd asks how it is used
				if l == "用的脚本（MAA / M9A / …）：" {
					continue
				}
				if l == "AUTO-MAS 版本：" {
					l = configTail[0]
				}
				wl = append(wl, f.modavdLine(l))
			}
			if len(wl) < 3 || wl[0] != "" || wl[len(wl)-2] != "" {
				t.Fatalf("unexpected golden shape: %q", wl)
			}
			compareLines(t, "report-config", res.Lines, wl[1:len(wl)-2])
			if res.Message != wl[len(wl)-1] {
				t.Errorf("message %q, the script %q", res.Message, wl[len(wl)-1])
			}
			if res.Text != strings.Join(wl[1:len(wl)-2], "\r\n") || len(copied) != 1 || copied[0] != res.Text {
				t.Errorf("text / clipboard %q, %q", res.Text, copied)
			}
			for _, d := range *dialed {
				if d != "127.0.0.1:"+strconv.Itoa(f.adbPort) {
					t.Errorf("dialed %s", d)
				}
			}
			if name == "bare" && len(*dialed) != 0 {
				t.Errorf("no adb server listens, yet dialed %v", *dialed)
			}
		})
	}
}
