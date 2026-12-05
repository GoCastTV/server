package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAssetsAreNotCached(t *testing.T) {
	handler := New(http.NotFoundHandler())
	for _, path := range []string{"/", "/remote.css", "/remote.js", "/icons.css"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if got := response.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s Cache-Control = %q, want no-store", path, got)
		}
	}
}

func TestWebRoutes(t *testing.T) {
	fallback := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	})
	handler := New(fallback)
	cases := []struct {
		method, path, body string
		status             int
	}{
		{"GET", "/", "Chromecast Remote", 200},
		{"GET", "/", "Send text", 200},
		{"GET", "/", "keyboard-line", 200},
		{"GET", "/remote.js", "request('devices')", 200},
		{"GET", "/remote.js", "request('text'", 200},
		{"GET", "/remote.css", ".dpad", 200},
		{"GET", "/remote.css", ".text-entry", 200},
		{"GET", "/icons.css", "icon--majesticons", 200},
		{"GET", "/icons.css", "icon--majesticons--keyboard-line", 200},
		{"POST", "/api/key", "", 202},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(tc.method, tc.path, nil))
			if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.body) {
				t.Fatalf("got status %d, want %d with body containing %q", response.Code, tc.status, tc.body)
			}
		})
	}
}
