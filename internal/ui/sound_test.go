//go:build windows

package ui

import (
	"net/http"
	"testing"

	"modavd/internal/avd"
	"modavd/internal/errs"
)

// TestSoundPatch: PATCH takes sound as one of the three modes or the boolean of callers from before
// ModAVD/ModAVD#373 (true always, false off), and answers with the mode string; anything else is refused before the
// manager.
func TestSoundPatch(t *testing.T) {
	h := newHarness(t, nil)
	for _, c := range []struct {
		body string
		want avd.SoundMode
	}{
		{`{"sound":"always"}`, avd.SoundAlways}, {`{"sound":"window"}`, avd.SoundWindow}, {`{"sound":"off"}`, avd.SoundOff},
		{`{"sound":true}`, avd.SoundAlways}, {`{"sound":false}`, avd.SoundOff},
	} {
		var result struct {
			Instance struct {
				Config struct {
					Sound string `json:"sound"`
				} `json:"config"`
			} `json:"instance"`
			Applied map[string]any `json:"applied"`
		}
		expect(t, h.do("PATCH", "/api/instances/3", c.body), http.StatusOK, &result)
		if result.Instance.Config.Sound != string(c.want) || result.Applied["sound"] != string(c.want) {
			t.Fatalf("%s: result %+v", c.body, result)
		}
		h.f.mu.Lock()
		req := h.f.updated[len(h.f.updated)-1]
		h.f.mu.Unlock()
		if req.Sound == nil || *req.Sound != c.want {
			t.Fatalf("%s: request %+v", c.body, req)
		}
	}
	h.f.mu.Lock()
	before := len(h.f.updated)
	h.f.mu.Unlock()
	for _, body := range []string{`{"sound":"loud"}`, `{"sound":1}`, `{"sound":""}`} {
		expectError(t, h.do("PATCH", "/api/instances/3", body), http.StatusBadRequest, errs.InvalidArgument)
	}
	h.f.mu.Lock()
	after := len(h.f.updated)
	h.f.mu.Unlock()
	if after != before {
		t.Fatalf("a bad sound reached the manager: %d updates", after-before)
	}
}
