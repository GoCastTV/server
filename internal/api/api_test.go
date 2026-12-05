package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/GoCastTV/server/internal/discovery"
	"github.com/GoCastTV/server/internal/remote"
)

type stubRemote struct {
	enqueueKeyCalls  *int
	enqueueKeyErr    error
	enqueuedKey      *remote.Key
	enqueueTextCalls *int
	enqueueTextErr   error
	enqueuedText     *string
	enqueuedReplace  *bool
	textStatusCalls  *int
	textStatus       remote.TextField
	textStatusErr    error
}

func (stubRemote) StartPairing(context.Context, netip.Addr, *string) (remote.PairingInfo, error) {
	return remote.PairingInfo{ID: "test", ExpiresAt: time.Now().Add(120 * time.Second)}, nil
}
func (stubRemote) ConfirmPairing(_ context.Context, _, code string) error {
	if code == "" {
		return remote.ErrInvalidCode
	}
	return nil
}
func (s stubRemote) EnqueueKey(_ context.Context, _ netip.Addr, key remote.Key) error {
	if s.enqueueKeyCalls != nil {
		*s.enqueueKeyCalls = *s.enqueueKeyCalls + 1
	}
	if s.enqueuedKey != nil {
		*s.enqueuedKey = key
	}
	return s.enqueueKeyErr
}

// EnqueueText mirrors the remote admission rules the handler relies on:
// appends reject empty text and replacements reject whitespace-only text.
func (s stubRemote) EnqueueText(_ context.Context, _ netip.Addr, text string, replace bool) error {
	if s.enqueueTextCalls != nil {
		*s.enqueueTextCalls = *s.enqueueTextCalls + 1
	}
	if s.enqueuedText != nil {
		*s.enqueuedText = text
	}
	if s.enqueuedReplace != nil {
		*s.enqueuedReplace = replace
	}
	if s.enqueueTextErr != nil {
		return s.enqueueTextErr
	}
	if replace {
		if text != "" && strings.TrimSpace(text) == "" {
			return remote.ErrInvalidText
		}
		return nil
	}
	if strings.TrimSpace(text) == "" {
		return remote.ErrInvalidText
	}
	return nil
}

func (s stubRemote) TextStatus(_ context.Context, _ netip.Addr) (remote.TextField, error) {
	if s.textStatusCalls != nil {
		*s.textStatusCalls = *s.textStatusCalls + 1
	}
	return s.textStatus, s.textStatusErr
}

func (stubRemote) Connect(context.Context, netip.Addr) error { return nil }
func (stubRemote) Devices() []remote.DeviceStatus            { return []remote.DeviceStatus{} }
func (stubRemote) DeleteDevice(_ context.Context, ip netip.Addr) error {
	if ip.String() != "192.168.1.38" {
		return remote.ErrDeviceNotFound
	}
	return nil
}

func (stubRemote) SetAlias(context.Context, netip.Addr, string) error { return nil }

func TestRequests(t *testing.T) {
	for _, tc := range []struct {
		name, method, path, media, body string
		status                          int
		stub                            *stubRemote
	}{
		{"start", "POST", "/api/pairing", "application/json", `{"ip":"192.168.1.38"}`, 201, nil},
		{"confirm", "POST", "/api/pairing/confirm", "application/json", `{"id":"test","code":"543210"}`, 204, nil},
		{"missing code", "POST", "/api/pairing/confirm", "application/json", `{"id":"test"}`, 400, nil},
		{"code type", "POST", "/api/pairing/confirm", "application/json", `{"id":"test","code":7}`, 400, nil},
		{"invalid code", "POST", "/api/pairing/confirm", "application/json", `{"id":"test","code":""}`, 422, nil},
		{"unknown field", "POST", "/api/pairing", "application/json", `{"host":"tv"}`, 400, nil},
		{"trailing JSON", "POST", "/api/pairing", "application/json", `{"ip":"192.168.1.38"}{}`, 400, nil},
		{"content type", "POST", "/api/pairing", "text/plain", "{}", 415, nil},
		{"too large", "POST", "/api/pairing", "application/json", strings.Repeat(" ", 4097), 413, nil},
		{"method", "GET", "/api/key", "", "", 405, nil},
		{"route", "POST", "/other", "", "", 404, nil},
		{"pair with alias", "POST", "/api/pairing", "application/json", `{"ip":"192.168.1.38","alias":"Living room"}`, 201, nil},
		{"rename device", "PATCH", "/api/devices/192.168.1.38", "application/json", `{"alias":"Bedroom"}`, 204, nil},
		{"clear alias", "PATCH", "/api/devices/192.168.1.38", "application/json", `{"alias":""}`, 204, nil},
		{"missing alias", "PATCH", "/api/devices/192.168.1.38", "application/json", `{}`, 400, nil},
		{"list devices", "GET", "/api/devices", "", "", 200, nil},
		{"delete device", "DELETE", "/api/devices/192.168.1.38", "", "", 204, nil},
		{"delete unknown", "DELETE", "/api/devices/192.168.1.39", "", "", 404, nil},
		{"key without device", "POST", "/api/key", "application/json", `{"key":"home"}`, 400, nil},
		{"connect device", "POST", "/api/connect", "application/json", `{"ip":"192.168.1.38"}`, 204, nil},

		{"unpaired", "POST", "/api/key", "application/json", `{"ip":"192.168.1.38","key":"home"}`, 409, &stubRemote{enqueueKeyErr: remote.ErrPairingRequired}},
		{"key valid", "POST", "/api/key", "application/json", `{"ip":"192.168.1.38","key":"home"}`, 202, nil},
		{"text valid", "POST", "/api/text", "application/json", `{"ip":"192.168.1.38","text":"hello"}`, 202, nil},
		{"text content type", "POST", "/api/text", "text/plain", "{}", 415, nil},
		{"text too large", "POST", "/api/text", "application/json", strings.Repeat(" ", 4097), 413, nil},
		{"text method", "GET", "/api/text", "", "", 405, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := stubRemote{}
			if tc.stub != nil {
				stub = *tc.stub
			}
			handler := New(stub)
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.media)
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != tc.status {
				t.Fatalf("status=%d, want=%d, body=%s", res.Code, tc.status, res.Body)
			}
		})
	}
}

func TestTextEndpoint(t *testing.T) {
	calls := 0
	var sent string
	handler := New(stubRemote{enqueueTextCalls: &calls, enqueuedText: &sent})
	for _, tc := range []struct {
		name, body string
		status     int
		calls      int
	}{
		{"valid", `{"ip":"192.168.1.38","text":"héllo 👋 世界"}`, 202, 1},
		{"missing text", `{"ip":"192.168.1.38"}`, 400, 0},
		{"null text", `{"ip":"192.168.1.38","text":null}`, 400, 0},
		{"missing ip", `{"text":"hello"}`, 400, 0},
		{"null ip", `{"ip":null,"text":"hello"}`, 400, 0},
		{"invalid ip", `{"ip":"8.8.8.8","text":"hello"}`, 400, 0},
		{"unknown field", `{"ip":"192.168.1.38","text":"hello","extra":1}`, 400, 0},
		{"trailing json", `{"ip":"192.168.1.38","text":"hello"}{}`, 400, 0},
		{"invalid utf8", "{\"ip\":\"192.168.1.38\",\"text\":\"\xff\"}", 400, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, sent = 0, ""
			req := httptest.NewRequest(http.MethodPost, "/api/text", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != tc.status {
				t.Fatalf("status=%d, want=%d, body=%s", res.Code, tc.status, res.Body)
			}
			if calls != tc.calls {
				t.Fatalf("EnqueueText calls=%d, want=%d", calls, tc.calls)
			}
			if tc.status == http.StatusAccepted {
				if res.Body.Len() != 0 || res.Header().Get("Content-Type") != "" {
					t.Fatalf("admission response has a body: %q (%q)", res.Body, res.Header().Get("Content-Type"))
				}
			}
			if tc.name == "valid" && sent != "héllo 👋 世界" {
				t.Fatalf("EnqueueText text=%q, want preserved text", sent)
			}
			if tc.name == "invalid utf8" && !strings.Contains(res.Body.String(), "invalid_text") {
				t.Fatalf("body %q does not contain invalid_text", res.Body)
			}
		})
	}
}

func TestTextErrorMapping(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"invalid text", remote.ErrInvalidText, 400, "invalid_text"},
		{"device not found", remote.ErrDeviceNotFound, 404, "device_not_found"},
		{"ime not supported", remote.ErrIMENotSupported, 409, "ime_not_supported"},
		{"busy", remote.ErrBusy, 409, "busy"},
		{"pairing required", remote.ErrPairingRequired, 409, "pairing_required"},
		{"queue full", remote.ErrQueueFull, 429, "queue_full"},
		{"unavailable", remote.ErrUnavailable, 503, "device_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			handler := New(stubRemote{enqueueTextCalls: &calls, enqueueTextErr: tc.err})
			req := httptest.NewRequest(http.MethodPost, "/api/text", strings.NewReader(`{"ip":"192.168.1.38","text":"hello"}`))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != tc.status {
				t.Fatalf("status=%d, want=%d, body=%s", res.Code, tc.status, res.Body)
			}
			if calls != 1 {
				t.Fatalf("EnqueueText calls=%d, want=1", calls)
			}
			if !strings.Contains(res.Body.String(), tc.code) {
				t.Fatalf("body %q does not contain %q", res.Body, tc.code)
			}
		})
	}
}

func TestTextMethodNotAllowed(t *testing.T) {
	response := httptest.NewRecorder()
	New(stubRemote{}).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/text", nil))
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status=%d, want=405", response.Code)
	}
	if allow := response.Header().Get("Allow"); allow != http.MethodPost {
		t.Fatalf("Allow=%q, want POST", allow)
	}
}

func TestTextFieldRouter(t *testing.T) {
	for _, tc := range []struct {
		name, method, path, allow string
		status, wantCalls         int
	}{
		{"legacy text rejects GET", http.MethodGet, "/api/text", http.MethodPost, 405, 0},
		{"field rejects POST", http.MethodPost, "/api/text/192.168.1.38", http.MethodGet, 405, 0},
		{"field rejects DELETE", http.MethodDelete, "/api/text/192.168.1.38", http.MethodGet, 405, 0},
		{"field accepts GET", http.MethodGet, "/api/text/192.168.1.38", "", 200, 1},
		{"empty field path", http.MethodGet, "/api/text/", "", 404, 0},
		{"nested field path", http.MethodGet, "/api/text/192.168.1.38/extra", "", 404, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			response := httptest.NewRecorder()
			New(stubRemote{textStatusCalls: &calls}).ServeHTTP(response, httptest.NewRequest(tc.method, tc.path, nil))
			if response.Code != tc.status {
				t.Fatalf("status=%d, want=%d, body=%s", response.Code, tc.status, response.Body)
			}
			if allow := response.Header().Get("Allow"); allow != tc.allow {
				t.Fatalf("Allow=%q, want=%q", allow, tc.allow)
			}
			if calls != tc.wantCalls {
				t.Fatalf("TextStatus calls=%d, want=%d", calls, tc.wantCalls)
			}
		})
	}
}

func TestTextStatusEndpoint(t *testing.T) {
	t.Run("available", func(t *testing.T) {
		field := remote.TextField{Available: true, Text: "hello", Start: 5, End: 5, Label: "Search"}
		response := httptest.NewRecorder()
		New(stubRemote{textStatus: field}).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/text/192.168.1.38", nil))
		if response.Code != http.StatusOK {
			t.Fatalf("status=%d, want=200, body=%s", response.Code, response.Body)
		}
		if got := response.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control=%q, want no-store", got)
		}
		var got remote.TextField
		if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got != field {
			t.Fatalf("field=%+v, want %+v", got, field)
		}
	})
	t.Run("unavailable", func(t *testing.T) {
		response := httptest.NewRecorder()
		New(stubRemote{}).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/text/192.168.1.38", nil))
		if response.Code != http.StatusOK {
			t.Fatalf("status=%d, want=200, body=%s", response.Code, response.Body)
		}
		if got := response.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control=%q, want no-store", got)
		}
		var got remote.TextField
		if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got != (remote.TextField{}) {
			t.Fatalf("field=%+v, want zero", got)
		}
	})
	t.Run("invalid ip", func(t *testing.T) {
		calls := 0
		response := httptest.NewRecorder()
		New(stubRemote{textStatusCalls: &calls}).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/text/8.8.8.8", nil))
		if response.Code != http.StatusBadRequest {
			t.Fatalf("status=%d, want=400, body=%s", response.Code, response.Body)
		}
		if !strings.Contains(response.Body.String(), "invalid_ip") {
			t.Fatalf("body %q does not contain invalid_ip", response.Body)
		}
		if calls != 0 {
			t.Fatalf("TextStatus calls=%d, want=0", calls)
		}
	})
	t.Run("device not found", func(t *testing.T) {
		response := httptest.NewRecorder()
		New(stubRemote{textStatusErr: remote.ErrDeviceNotFound}).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/text/192.168.1.38", nil))
		if response.Code != http.StatusNotFound {
			t.Fatalf("status=%d, want=404, body=%s", response.Code, response.Body)
		}
		if !strings.Contains(response.Body.String(), "device_not_found") {
			t.Fatalf("body %q does not contain device_not_found", response.Body)
		}
	})
}

func TestTextReplaceRouting(t *testing.T) {
	for _, tc := range []struct {
		name, body    string
		status, calls int
		replace       bool
		wantText      string
	}{
		{"append default", `{"ip":"192.168.1.38","text":"hello"}`, 202, 1, false, "hello"},
		{"append explicit false", `{"ip":"192.168.1.38","text":"hello","replace":false}`, 202, 1, false, "hello"},
		{"replace", `{"ip":"192.168.1.38","text":"hello","replace":true}`, 202, 1, true, "hello"},
		{"clear", `{"ip":"192.168.1.38","text":"","replace":true}`, 202, 1, true, ""},
		{"empty append rejected", `{"ip":"192.168.1.38","text":""}`, 400, 1, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			var text string
			var replace bool
			handler := New(stubRemote{
				enqueueTextCalls: &calls,
				enqueuedText:     &text,
				enqueuedReplace:  &replace,
			})
			request := httptest.NewRequest(http.MethodPost, "/api/text", strings.NewReader(tc.body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != tc.status {
				t.Fatalf("status=%d, want=%d, body=%s", response.Code, tc.status, response.Body)
			}
			if calls != tc.calls {
				t.Fatalf("EnqueueText calls=%d, want=%d", calls, tc.calls)
			}
			if replace != tc.replace {
				t.Fatalf("EnqueueText replace=%t, want=%t", replace, tc.replace)
			}
			if text != tc.wantText {
				t.Fatalf("EnqueueText text=%q, want %q", text, tc.wantText)
			}
			if tc.name == "empty append rejected" && !strings.Contains(response.Body.String(), "invalid_text") {
				t.Fatalf("body %q does not contain invalid_text", response.Body)
			}
		})
	}
}

func TestTextErrorsDoNotEchoText(t *testing.T) {
	const secret = "super-secret-value"
	for _, tc := range []struct {
		name   string
		stub   stubRemote
		status int
	}{
		{"append protocol", stubRemote{enqueueTextErr: remote.ErrProtocol}, http.StatusBadGateway},
		{"replace protocol", stubRemote{enqueueTextErr: remote.ErrProtocol}, http.StatusBadGateway},
		{"append queue full", stubRemote{enqueueTextErr: remote.ErrQueueFull}, http.StatusTooManyRequests},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"ip":"192.168.1.38","text":"` + secret + `"`
			if strings.Contains(tc.name, "replace") {
				body += `,"replace":true`
			}
			body += "}"
			request := httptest.NewRequest(http.MethodPost, "/api/text", strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			New(tc.stub).ServeHTTP(response, request)
			if response.Code != tc.status {
				t.Fatalf("status=%d, want=%d, body=%s", response.Code, tc.status, response.Body)
			}
			if strings.Contains(response.Body.String(), secret) {
				t.Fatalf("error body %q echoes the text", response.Body)
			}
		})
	}
}

func TestKeyEndpoint(t *testing.T) {
	calls := 0
	var key remote.Key
	handler := New(stubRemote{enqueueKeyCalls: &calls, enqueuedKey: &key})
	request := httptest.NewRequest(http.MethodPost, "/api/key", strings.NewReader(`{"ip":"192.168.1.38","key":"home"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusAccepted {
		t.Fatalf("status=%d, want=202, body=%s", response.Code, response.Body)
	}
	if calls != 1 {
		t.Fatalf("EnqueueKey calls=%d, want=1", calls)
	}
	if key != "home" {
		t.Fatalf("EnqueueKey key=%q, want home", key)
	}
	if response.Body.Len() != 0 || response.Header().Get("Content-Type") != "" {
		t.Fatalf("admission response has a body: %q (%q)", response.Body, response.Header().Get("Content-Type"))
	}
}

func TestKeyErrorMapping(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"invalid key", remote.ErrInvalidKey, 400, "invalid_key"},
		{"device not found", remote.ErrDeviceNotFound, 404, "device_not_found"},
		{"ime not supported", remote.ErrIMENotSupported, 409, "ime_not_supported"},
		{"busy", remote.ErrBusy, 409, "busy"},
		{"pairing required", remote.ErrPairingRequired, 409, "pairing_required"},
		{"queue full", remote.ErrQueueFull, 429, "queue_full"},
		{"unavailable", remote.ErrUnavailable, 503, "device_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			handler := New(stubRemote{enqueueKeyCalls: &calls, enqueueKeyErr: tc.err})
			request := httptest.NewRequest(http.MethodPost, "/api/key", strings.NewReader(`{"ip":"192.168.1.38","key":"home"}`))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != tc.status {
				t.Fatalf("status=%d, want=%d, body=%s", response.Code, tc.status, response.Body)
			}
			if calls != 1 {
				t.Fatalf("EnqueueKey calls=%d, want=1", calls)
			}
			if !strings.Contains(response.Body.String(), tc.code) {
				t.Fatalf("body %q does not contain %q", response.Body, tc.code)
			}
			if !strings.Contains(response.Body.String(), "message") {
				t.Fatalf("body %q has no message", response.Body)
			}
		})
	}
}

func TestDiscoverReportsSavedAddresses(t *testing.T) {
	saved := netip.MustParseAddr("192.168.1.38")
	nearby := netip.MustParseAddr("192.168.1.42")
	handler := newHandler(discoveryRemote{saved: saved}, func(ctx context.Context) ([]discovery.Device, error) {
		return []discovery.Device{{Name: "Living room", IP: saved}, {Name: "Bedroom", IP: nearby}}, nil
	})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/discover", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status: %d, want 200", response.Code)
	}
	var result []struct {
		IP     netip.Addr
		Paired bool
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result) != 2 || result[0].IP != saved || !result[0].Paired || result[1].IP != nearby || result[1].Paired {
		t.Fatalf("unexpected discovery response: %+v", result)
	}
}

type discoveryRemote struct {
	stubRemote
	saved netip.Addr
}

func (r discoveryRemote) Devices() []remote.DeviceStatus {
	return []remote.DeviceStatus{{IP: r.saved}}
}

func TestDiscoverUnavailable(t *testing.T) {
	handler := newHandler(stubRemote{}, func(context.Context) ([]discovery.Device, error) {
		return nil, errors.New("discovery failed")
	})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/discover", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status: %d, want 503", response.Code)
	}
	if body := response.Body.String(); !strings.Contains(body, "discovery_unavailable") {
		t.Fatalf("body %q does not contain discovery_unavailable", body)
	}
}
