package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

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
		{"GET", "/remote.js", "request('devices')", 200},
		{"GET", "/remote.css", ".dpad", 200},
		{"GET", "/icons.css", "icon--majesticons", 200},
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
