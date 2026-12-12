//go:build windows

package emu

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"modavd/internal/appproxy"
	"modavd/internal/appproxy/testproxy"
	"modavd/internal/errs"
	"modavd/internal/jsonord"
)

func startTestProxy(t *testing.T, mode testproxy.Mode) *testproxy.Proxy {
	t.Helper()
	p, err := testproxy.Start(testproxy.Options{Mode: mode})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

// deadPort is a loopback port nobody listens on.
func deadPort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	return port
}

// noHostProxy clears the proxy variables, so auto finds what the test sets (and the Windows settings, which a test
// cannot fake from here, are only read when none is set).
func noHostProxy(t *testing.T) {
	for _, k := range []string{"ALL_PROXY", "all_proxy", "HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy",
		"NO_PROXY", "no_proxy"} {
		t.Setenv(k, "")
	}
}

func TestAppProxyClearServer(t *testing.T) {
	m, _ := opsTestManager(t)
	ctx := t.Context()
	i := 3
	if _, err := m.Create(ctx, CreateRequest{filesOnly: true, Index: &i}); err != nil {
		t.Fatal(err)
	}
	old, err := jsonord.Parse([]byte(`{"enabled":true,"server":"http://10.0.2.2:7890","apps":["a.b"],"dns":"1.1.1.1:53","extra":"keep"}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Root.UpdateInstanceMeta(i, map[string]*jsonord.Value{appproxy.MetaKey: old}); err != nil {
		t.Fatal(err)
	}
	empty, off := "", false
	if _, err := m.SetAppProxy(ctx, i, appproxy.Change{Server: &empty}); errs.CodeOf(err) != errs.InvalidArgument {
		t.Fatalf("clear while enabled: %v", err)
	}
	if r, err := m.AppProxy(ctx, i); err != nil || !r.Enabled || r.Server != "http://10.0.2.2:7890" {
		t.Fatalf("rejected change: %+v %v", r, err)
	}
	for range 2 {
		r, err := m.SetAppProxy(ctx, i, appproxy.Change{Enabled: &off, Server: &empty})
		if err != nil || r.Enabled || r.Server != "" || r.Applied != "off" {
			t.Fatalf("clear: %+v %v", r, err)
		}
		r, err = m.AppProxy(ctx, i)
		if err != nil || r.Enabled || r.Server != "" || !slices.Equal(r.Apps, []string{"a.b"}) || r.DNS != "1.1.1.1:53" {
			t.Fatalf("read back: %+v %v", r, err)
		}
		if v, _ := m.Root.InstanceMeta(i).Get(appproxy.MetaKey).Obj().Get("extra").Str(); v != "keep" {
			t.Fatal("lost unknown setting")
		}
	}
}

func TestAppProxySetting(t *testing.T) {
	m, _ := opsTestManager(t)
	ctx := context.Background()
	i := 3
	_, err := m.Create(ctx, CreateRequest{filesOnly: true, Index: &i})
	opsSkipIfNotImplemented(t, err)
	if err != nil {
		t.Fatal(err)
	}
	ptr := func(b bool) *bool { return &b }
	str := func(s string) *string { return &s }

	// never set
	r, err := m.AppProxy(ctx, i)
	if err != nil || r.Enabled || r.Server != "" || r.Apps == nil || len(r.Apps) != 0 || r.Guest != nil {
		t.Fatalf("unset: %+v %v", r, err)
	}
	if in, _ := m.Info(ctx, i); in.AppProxy != nil {
		t.Fatalf("summary of an unset proxy: %+v", in.AppProxy)
	}

	// on, an address without its kind: probed (a SOCKS5 proxy), loopback stored as the guest's 10.0.2.2
	p := startTestProxy(t, testproxy.ModeSOCKS5)
	port := p.Addr().Port()
	r, err = m.SetAppProxy(ctx, i, appproxy.Change{Enabled: ptr(true), Server: str(fmt.Sprintf("localhost:%d", port)),
		Add: []string{"com.example.game"}})
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("socks5://10.0.2.2:%d", port)
	if !r.Enabled || r.Server != want || !slices.Equal(r.Apps, []string{"com.example.game"}) || r.Applied != "next_boot" ||
		len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "10.0.2.2") {
		t.Fatalf("on: %+v", r)
	}
	// stored next to the other keys, in order
	meta := m.Root.InstanceMeta(i)
	if !meta.Has("memoryMb") || !slices.Equal(meta.Get(appproxy.MetaKey).Obj().Keys(), []string{"enabled", "server", "apps"}) {
		t.Fatalf("meta keys %v / %v", meta.Keys(), meta.Get(appproxy.MetaKey).Obj().Keys())
	}
	if in, _ := m.Info(ctx, i); in.AppProxy == nil || !in.AppProxy.Enabled || in.AppProxy.Apps != 1 || in.AppProxy.Server != want {
		t.Fatalf("summary %+v", in.AppProxy)
	}

	// off keeps the address and the list
	r, err = m.SetAppProxy(ctx, i, appproxy.Change{Enabled: ptr(false)})
	if err != nil || r.Enabled || r.Server != want || len(r.Apps) != 1 || r.Applied != "off" {
		t.Fatalf("off: %+v %v", r, err)
	}

	// refused changes leave it as it was
	dead := fmt.Sprintf("127.0.0.1:%d", deadPort(t))
	for name, c := range map[string]struct {
		ch   appproxy.Change
		code string
	}{
		"bad package":       {appproxy.Change{Add: []string{"not a package"}}, errs.InvalidArgument},
		"nobody there":      {appproxy.Change{Server: str(dead)}, errs.ProxyUnavailable},
		"not an address":    {appproxy.Change{Server: str("proxy.lan")}, errs.InvalidArgument},
		"name with a kind":  {appproxy.Change{Server: str("socks5://proxy.lan:1080")}, errs.InvalidArgument},
		"nothing to change": {appproxy.Change{}, errs.Usage},
	} {
		if _, err := m.SetAppProxy(ctx, i, c.ch); errs.CodeOf(err) != c.code {
			t.Errorf("%s: %v, want %s", name, err, c.code)
		}
	}
	if r, _ := m.AppProxy(ctx, i); r.Enabled || r.Server != want || len(r.Apps) != 1 {
		t.Fatalf("after refused changes: %+v", r)
	}

	// on with an address that does not answer: stored, with a warning
	r, err = m.SetAppProxy(ctx, i, appproxy.Change{Enabled: ptr(true), Server: str("http://" + dead)})
	if err != nil || r.Server != "http://10.0.2.2:"+strings.Split(dead, ":")[1] ||
		!slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "会断网") }) {
		t.Fatalf("dead proxy: %+v %v", r, err)
	}

	// auto: HTTPS_PROXY names an HTTP proxy, but the port speaks SOCKS5 too (a mixed port): SOCKS5 it is
	noHostProxy(t)
	t.Setenv("HTTPS_PROXY", fmt.Sprintf("http://127.0.0.1:%d", port))
	r, err = m.SetAppProxy(ctx, i, appproxy.Change{Server: str("auto"), Apps: &[]string{"a.b", "c.d"}})
	if err != nil || r.Server != want || !slices.Equal(r.Apps, []string{"a.b", "c.d"}) ||
		!slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "HTTPS_PROXY") }) {
		t.Fatalf("auto: %+v %v", r, err)
	}
	// auto with nothing set on the host: an error, nothing changed
	noHostProxy(t)
	t.Setenv("HTTPS_PROXY", "socks5://proxy.lan:1080") // a name: not usable in the guest, skipped
	if _, err := m.SetAppProxy(ctx, i, appproxy.Change{Server: str("auto")}); err != nil && errs.CodeOf(err) != errs.ProxyUnavailable {
		t.Fatalf("auto, nothing usable: %v", err)
	}

	// test: what speaks there, from the host
	if _, err := m.SetAppProxy(ctx, i, appproxy.Change{Server: str(fmt.Sprintf("socks5://127.0.0.1:%d", port))}); err != nil {
		t.Fatal(err)
	}
	noUDP := startTestProxy(t, testproxy.ModeSOCKS5NoUDP)
	if _, err := m.SetAppProxy(ctx, i, appproxy.Change{Server: str(fmt.Sprintf("socks5://127.0.0.1:%d", noUDP.Addr().Port()))}); err != nil {
		t.Fatal(err)
	}
	tr, err := m.TestAppProxy(ctx, i)
	if err != nil || tr.Kind != "socks5" || tr.UDP != "unsupported" || tr.HostAddr != noUDP.Addr().String() || tr.Guest != nil {
		t.Fatalf("test: %+v %v", tr, err)
	}

	// a value that is not a setting (not an object; an object with an address that is no proxy's) is not overwritten
	bad, err := jsonord.Parse([]byte(`{"enabled": true, "server": "socks5://proxy.lan:1080", "apps": ["a.b"]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []*jsonord.Value{jsonord.NewString("x"), bad} {
		if err := m.Root.UpdateInstanceMeta(i, map[string]*jsonord.Value{appproxy.MetaKey: v}); err != nil {
			t.Fatal(err)
		}
		if _, err := m.AppProxy(ctx, i); errs.CodeOf(err) != errs.MetadataUnreadable {
			t.Fatalf("bad value read: %v", err)
		}
		if _, err := m.SetAppProxy(ctx, i, appproxy.Change{Enabled: ptr(false)}); errs.CodeOf(err) != errs.MetadataUnreadable {
			t.Fatalf("bad value overwritten: %v", err)
		}
		if in, _ := m.Info(ctx, i); in.AppProxy == nil {
			t.Error("a bad value: no summary at all")
		}
	}
}

// startMixedProxy listens on a loopback port that answers both a SOCKS5 greeting and an HTTP CONNECT.
func startMixedProxy(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				br := bufio.NewReader(c)
				if b, err := br.Peek(1); err == nil && b[0] == 5 {
					var g [3]byte
					if _, err := io.ReadFull(br, g[:]); err == nil {
						c.Write([]byte{5, 0})
					}
					return
				}
				for {
					line, err := br.ReadString('\n')
					if err != nil {
						return
					}
					if line == "\r\n" {
						break
					}
				}
				c.Write([]byte("HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n"))
			}()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port
}

// TestAppProxyTestKeepsSavedScheme: a mixed port saved as http stays http when tested, with no scheme mismatch note.
func TestAppProxyTestKeepsSavedScheme(t *testing.T) {
	m, _ := opsTestManager(t)
	ctx := context.Background()
	i := 3
	_, err := m.Create(ctx, CreateRequest{filesOnly: true, Index: &i})
	opsSkipIfNotImplemented(t, err)
	if err != nil {
		t.Fatal(err)
	}
	port := startMixedProxy(t)
	server := fmt.Sprintf("http://127.0.0.1:%d", port)
	r, err := m.SetAppProxy(ctx, i, appproxy.Change{Server: &server})
	if err != nil || r.Server != fmt.Sprintf("http://10.0.2.2:%d", port) {
		t.Fatalf("save: %+v %v", r, err)
	}
	tr, err := m.TestAppProxy(ctx, i)
	if err != nil || tr.Kind != "http" || tr.UDPError != "" {
		t.Fatalf("test: %+v %v", tr, err)
	}
	if strings.Contains(tr.UDPError, "那个端口说的是") {
		t.Fatalf("scheme mismatch note: %q", tr.UDPError)
	}
}

// TestProbeAppProxy: the manager's 检测. No UDP proxy here (a real one would send the DNS query out).
func TestProbeAppProxy(t *testing.T) {
	ctx := context.Background()
	socks := startTestProxy(t, testproxy.ModeSOCKS5NoUDP)
	httpP := startTestProxy(t, testproxy.ModeHTTP)
	port := func(p *testproxy.Proxy) string { return fmt.Sprint(p.Addr().Port()) }

	// no kind: the one that answers; loopback becomes the guest's 10.0.2.2, and the notes say so
	r, err := ProbeAppProxy(ctx, " localhost:"+port(socks), true)
	if err != nil || r.Server != "socks5://10.0.2.2:"+port(socks) || r.HostAddr != "127.0.0.1:"+port(socks) || r.Kind != "socks5" ||
		r.UDP != "unsupported" || len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "10.0.2.2") {
		t.Fatalf("no kind: %+v %v", r, err)
	}
	// a kind that is not the one there: replaced, and said
	r, err = ProbeAppProxy(ctx, "socks5://127.0.0.1:"+port(httpP), false)
	if err != nil || r.Server != "http://10.0.2.2:"+port(httpP) || r.Kind != "http" || r.UDP != "" || len(r.Notes) != 2 ||
		!strings.Contains(r.Notes[1], "改成了 http://10.0.2.2:"+port(httpP)) {
		t.Fatalf("other kind: %+v %v", r, err)
	}
	// The guest's HTTP address goes straight to HTTP on the host's loopback.
	var connections atomic.Int32
	httpFirst := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			t.Errorf("expected CONNECT, got %s", r.Method)
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	httpFirst.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	httpFirst.Start()
	t.Cleanup(httpFirst.Close)
	hostAddress := httpFirst.Listener.Addr().String()
	guestServer := fmt.Sprintf("http://10.0.2.2:%d", httpFirst.Listener.Addr().(*net.TCPAddr).Port)
	r, err = ProbeAppProxy(ctx, guestServer, true)
	if err != nil || r.Server != guestServer || r.HostAddr != hostAddress || r.UDP != "unsupported" || len(r.Notes) != 0 {
		t.Fatalf("guest address: %+v %v", r, err)
	}
	if got := connections.Load(); got != 1 {
		t.Errorf("explicit HTTP opened %d connections, want only the HTTP probe", got)
	}
	r, err = ProbeAppProxy(ctx, "http://10.0.2.2:"+port(socks), false)
	if err != nil || r.Kind != "socks5" || len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "改成了 socks5://") {
		t.Fatalf("explicit HTTP with a SOCKS5 port: %+v %v", r, err)
	}
	for in, code := range map[string]string{
		"":                                       errs.Usage,
		"auto":                                   errs.Usage,
		"proxy.lan:1080":                         errs.InvalidArgument,
		"ftp://127.0.0.1:21":                     errs.InvalidArgument,
		fmt.Sprintf("127.0.0.1:%d", deadPort(t)): errs.ProxyUnavailable,
	} {
		if r, err := ProbeAppProxy(ctx, in, false); errs.CodeOf(err) != code {
			t.Errorf("%q: %+v %v, want %s", in, r, err, code)
		}
	}
}

// TestSuggestAppProxy: the manager's 从系统代理读取 (environment variables only: a test cannot set the Windows proxy).
func TestSuggestAppProxy(t *testing.T) {
	ctx := context.Background()
	socks := startTestProxy(t, testproxy.ModeSOCKS5NoUDP)
	noHostProxy(t)
	t.Setenv("ALL_PROXY", fmt.Sprintf("socks5://user:pw@127.0.0.1:%d", socks.Addr().Port()))
	r, err := SuggestAppProxy(ctx)
	if err != nil || r.Server != fmt.Sprintf("socks5://10.0.2.2:%d", socks.Addr().Port()) || len(r.Notes) != 2 ||
		!strings.Contains(r.Notes[0], "ALL_PROXY") || !strings.Contains(r.Notes[0], "账号密码") || !strings.Contains(r.Notes[1], "10.0.2.2") {
		t.Fatalf("ALL_PROXY: %+v %v", r, err)
	}
	// an HTTP proxy that does not answer now: taken as set, and said
	noHostProxy(t)
	dead := deadPort(t)
	t.Setenv("HTTP_PROXY", fmt.Sprintf("http://127.0.0.1:%d", dead))
	r, err = SuggestAppProxy(ctx)
	if err != nil || r.Server != fmt.Sprintf("http://10.0.2.2:%d", dead) || !strings.Contains(r.Notes[0], "现在连不上") {
		t.Fatalf("HTTP_PROXY down: %+v %v", r, err)
	}
}

func TestSettingValueKeepsOtherKeys(t *testing.T) {
	old, err := jsonord.Parse([]byte(`{"server": "socks5://10.0.2.2:1", "future": 1, "dns": "8.8.8.8:53"}`))
	if err != nil {
		t.Fatal(err)
	}
	v := settingValue(old, appproxy.Setting{Enabled: true, Server: "http://10.0.2.2:2", Apps: []string{"a.b"}})
	if got := v.Obj().Keys(); !slices.Equal(got, []string{"server", "future", "enabled", "apps"}) {
		t.Fatalf("keys %v", got)
	}
	s, err := settingOf(func() *jsonord.Obj { o := jsonord.NewObject(); o.Obj().Set(appproxy.MetaKey, v); return o.Obj() }())
	if err != nil || !s.Enabled || s.Server != "http://10.0.2.2:2" || s.DNS != "" || !slices.Equal(s.Apps, []string{"a.b"}) {
		t.Fatalf("round trip %+v %v", s, err)
	}
}

func TestSumOf(t *testing.T) {
	h := strings.Repeat("0123456789abcdef", 4)
	for out, want := range map[string]string{
		h + "  /data/local/tmp/modavd-proxy/modavd-proxyd\n": h,
		"": "",
		"sha256sum: /data/local/tmp/modavd-proxy/modavd-proxyd: No such file or directory": "",
		strings.ToUpper(h) + "  f": "",
		h[:63] + "  f":             "",
		"error: device offline":    "",
	} {
		if got := sumOf(out); got != want {
			t.Errorf("%q: %q", out, got)
		}
	}
}

func TestGuestSummary(t *testing.T) {
	s := appproxy.Setting{Enabled: true, Server: "socks5://10.0.2.2:7890", Apps: []string{"a.b", "c.d"}}
	st := &appproxy.Status{Rules: appproxy.RulesOK, Server: appproxy.ServerStatus{UDP: "ok"},
		Apps: []appproxy.AppStatus{{Package: "a.b", UID: 10100}, {Package: "c.d"}}}
	if got := guestSummary(s, st); got != "2 个应用（1 个已装）→ socks5://10.0.2.2:7890，UDP 可用，规则就位" {
		t.Errorf("%q", got)
	}
}
