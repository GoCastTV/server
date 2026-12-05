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
		{"cleared feedback", "text === '' ? 'Clear queued' : 'Text queued'"},
		{"default hint", "const defaultTextHint = textHint.textContent"},
		{"loading hint", "Reading the TV’s current text…"},
		{"editing hint", "Editing the TV’s current text."},
		{"unavailable hint", "Current TV text unavailable. Sending appends at the cursor."},
		{"empty hint", "The TV field is empty."},
		{"prefill guard", "!textEdited && textInput.value === ''"},
		{"late response guard", "load !== textLoad || !textDialog.open || target !== textTarget"},
		{"enter key request", "enqueueKey('enter', target)"},
		{"enter only for non-empty text", "if (text !== '') {"},
		{"enter failure warning", "Text queued, but Enter failed."},
		{"202 accepted", "if (response.status === 202 || response.status === 204) return;"},
		{"queue full translation", "queue_full: '"},
		{"local queue limit", "const QUEUE_LIMIT = 64;"},
		{"local queue ttl", "const QUEUE_TTL = 30000;"},
		{"discard by target", "target !== undefined && item.target !== target"},
		{"shared prewarm", "warming.get(target)"},
		{"drain prewarm", "await ensureWarm(item.target)"},
		{"warmed prune", "for (const ip of warmed) {"},
		{"warmed prune delete", "if (!present.has(ip)) warmed.delete(ip)"},
		{"key enqueue", "enqueueKey(button.dataset.key)"},
		{"text enqueue", "enqueueText({ ip: target, text, replace: textField.available })"},
		{"key error refresh", "message(byId('feedback'), error.code === 'queue_full' ? errors.queue_full : error.message);\n  void refresh();"},
		{"text error refresh", "message(textFeedback, error.message + suffix);\n    void refresh();"},
		{"refresh guard", "if (refreshing) return;"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(body, tc.want) {
				t.Errorf("remote.js missing %q", tc.want)
			}
		})
	}
	for _, forbidden := range []string{"localStorage", "sessionStorage", "Field cleared", "Text sent"} {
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
