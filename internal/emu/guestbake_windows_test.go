//go:build windows

package emu

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"modavd/internal/adb"
	"modavd/internal/guestpatch"
	"modavd/internal/hmfix"
	"modavd/internal/instsettings"
	"modavd/internal/logx"
	"modavd/internal/ndkfix"
	"modavd/internal/vkfix"
	"modavd/internal/win"
)

// TestBakeWith: the one guest command a boot runs (unbake, then bake with the image id; with direct chaining's init
// script, its cache written first), and when there is none: no image record (unbake still runs when switched off), another modavd holding the bridge lock, libfix.sh not pushed.
func TestBakeWith(t *testing.T) {
	sys, ven := strings.Repeat("a1", 32), strings.Repeat("b2", 32)
	all := guestpatch.ForABI("x86_64", guestpatch.Options{GfxWatchdog: true, NDKTable: true})
	on, off := instsettings.Defaults(), instsettings.Defaults()
	off.BakeLibPatches = false
	noChain := instsettings.Defaults()
	noChain.NDKDirectChain = nil
	withRC := append(append([]guestpatch.Profile(nil), all...), chainSwitchProfile)
	cases := []struct {
		name     string
		record   bool
		settings instsettings.Settings
		locked   bool
		pushFail bool
		out      string
		want     string // the command; "" none
		has      string // in an info line
	}{
		{name: "bake", record: true, settings: on, out: gfLine(gfNDK, "BAKED "+ndkfix.TableFixSHA256) + "DONE\r\n",
			want: chainSwitchWrite() + "; " + libFixBakeCommand("/r", sys[:16]+"-"+ven[:16], withRC, nil), has: "已写进实例自己的覆盖层"},
		{name: "empty direct chaining list", record: true, settings: noChain, out: "DONE\r\n",
			want: libFixBakeCommand("/r", sys[:16]+"-"+ven[:16], all, []string{chainSwitchProfile.GuestPath})},
		{name: "no image record", settings: on, has: "没有系统镜像的核对记录"},
		{name: "switched off", settings: off, out: hmfix.GuestPath + " UNBAKED\r\nDONE\r\n",
			want: libFixBakeCommand("/r", "", nil, []string{vkfix.GuestPath, ndkfix.GuestPath, hmfix.GuestPath, chainSwitchProfile.GuestPath}), has: "已从覆盖层删掉"},
		{name: "bridge lock held", record: true, settings: on, locked: true, has: "执行桥正由另一次 modavd 在动"},
		{name: "push failed", record: true, settings: on, pushFail: true},
	}
	for _, c := range cases {
		m := markerTestManager(t)
		var lines []logLine
		m.Log = logx.New(func(level logx.Level, msg string) { lines = append(lines, logLine{level, msg}) })
		dir := t.TempDir()
		if c.record {
			data := `{"system.img": {"sha256": "` + sys + `"}, "vendor.img": {"sha256": "` + ven + `"}}`
			if err := os.WriteFile(filepath.Join(dir, bridgeBackingFile), []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if c.locked {
			l, ok, err := win.TryLock(m.lockPath(3, "bridge"))
			if err != nil || !ok {
				t.Fatal(err)
			}
			defer l.Unlock()
		}
		var got []string
		m.bakeWith(3, dir, "x86_64", all, c.settings, func() (string, bool) { return "/r", !c.pushFail },
			func(command string, _ time.Duration) adb.Result {
				got = append(got, command)
				return adb.Result{Out: c.out}
			})
		var want []string
		if c.want != "" {
			want = []string{c.want}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: commands %q, want %q", c.name, got, want)
		}
		found := c.has == ""
		for _, l := range lines {
			found = found || (l.level == logx.Info && strings.Contains(l.msg, c.has))
			if l.level == logx.Warn {
				t.Errorf("%s: warning %q", c.name, l.msg)
			}
		}
		if !found {
			t.Errorf("%s: no line with %q in %v", c.name, c.has, lines)
		}
	}
}
