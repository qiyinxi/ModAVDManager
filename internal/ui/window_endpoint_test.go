package ui

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWindowEndpointDoesNothingWhileClosing(t *testing.T) {
	s := &server{windowClosing: true}
	w := httptest.NewRecorder()
	s.handleWindow(w, httptest.NewRequest(http.MethodPost, "/api/window", nil))
	if w.Code != http.StatusNoContent {
		t.Fatalf("status %d, want %d", w.Code, http.StatusNoContent)
	}
}
