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

func TestRemoteTextFieldAssets(t *testing.T) {
	handler := New(http.NotFoundHandler())
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/remote.js", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /remote.js status = %d, want %d", response.Code, http.StatusOK)
	}
	body := response.Body.String()

	cases := []struct{ name, want string }{
		{"field lookup", "request('text/' + encodeURIComponent(target))"},
		{"replace flag", "replace: textField.available"},
		{"cleared feedback", "text === '' ? 'Field cleared' : 'Text sent'"},
		{"default hint", "const defaultTextHint = textHint.textContent"},
		{"loading hint", "Reading the TV’s current text…"},
		{"editing hint", "Editing the TV’s current text."},
		{"unavailable hint", "Current TV text unavailable. Sending appends at the cursor."},
		{"empty hint", "The TV field is empty."},
		{"prefill guard", "!textEdited && textInput.value === ''"},
		{"late response guard", "load !== textLoad || !textDialog.open || target !== textTarget"},
		{"enter key request", "request('key', { ip: target, key: 'enter' })"},
		{"enter only for non-empty text", "if (text !== '') {"},
		{"enter failure warning", "Text sent, but Enter failed."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(body, tc.want) {
				t.Errorf("remote.js missing %q", tc.want)
			}
		})
	}
	for _, forbidden := range []string{"localStorage", "sessionStorage"} {
		t.Run("no "+forbidden, func(t *testing.T) {
			if strings.Contains(body, forbidden) {
				t.Errorf("remote.js must not use %s", forbidden)
			}
		})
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
		{"GET", "/", `<p id="text-hint" class="hint" aria-live="polite" aria-atomic="true">`, 200},
		{"GET", "/remote.js", "request('devices')", 200},
		{"GET", "/remote.js", "request('text/' + encodeURIComponent(target))", 200},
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
