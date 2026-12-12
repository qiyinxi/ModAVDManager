//go:build windows

// Copyright 2026 jinghero. All rights reserved.

package ui

import (
	"net/http"
	"testing"
)

// The page no longer reads Android's current language and time zone (ModAVD/ModAVD#372): the endpoint is gone. The
// update endpoint still takes both choices, set once at the next cold launch.
func TestRegionalHTTP(t *testing.T) {
	h := newHarness(t, nil)
	res := h.do("GET", "/api/instances/3/regional", nil)
	res.Body.Close()
	if res.StatusCode == http.StatusOK {
		t.Fatalf("the guest regional read is still served: %d", res.StatusCode)
	}
	expect(t, h.do("PATCH", "/api/instances/3", `{"language":"host","time_zone":"Etc/UTC"}`), http.StatusOK, nil)
	h.f.mu.Lock()
	req := h.f.updated[len(h.f.updated)-1]
	h.f.mu.Unlock()
	if req.Language == nil || *req.Language != "host" || req.TimeZone == nil || *req.TimeZone != "Etc/UTC" {
		t.Fatalf("lost regional fields: %+v", req)
	}
}
