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

	"github.com/lucasmenendez/gocast-tv/internal/discovery"
	"github.com/lucasmenendez/gocast-tv/internal/remote"
)

type stubRemote struct {
	sendTextCalls    *int
	sendTextErr      error
	sentText         *string
	replaceTextCalls *int
	replaceTextErr   error
	replacedText     *string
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
func (stubRemote) SendKey(context.Context, netip.Addr, remote.Key) error {
	return remote.ErrPairingRequired
}
func (s stubRemote) SendText(_ context.Context, _ netip.Addr, text string) error {
	if s.sendTextCalls != nil {
		*s.sendTextCalls = *s.sendTextCalls + 1
	}
	if s.sentText != nil {
		*s.sentText = text
	}
	if s.sendTextErr != nil {
		return s.sendTextErr
	}
	if text == "" {
		return remote.ErrInvalidText
	}
	return nil
}

func (s stubRemote) ReplaceText(_ context.Context, _ netip.Addr, text string) error {
	if s.replaceTextCalls != nil {
		*s.replaceTextCalls = *s.replaceTextCalls + 1
	}
	if s.replacedText != nil {
		*s.replacedText = text
	}
	return s.replaceTextErr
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
	handler := New(stubRemote{})
	for _, tc := range []struct {
		name, method, path, media, body string
		status                          int
	}{
		{"start", "POST", "/api/pairing", "application/json", `{"ip":"192.168.1.38"}`, 201},
		{"confirm", "POST", "/api/pairing/confirm", "application/json", `{"id":"test","code":"543210"}`, 204},
		{"missing code", "POST", "/api/pairing/confirm", "application/json", `{"id":"test"}`, 400},
		{"code type", "POST", "/api/pairing/confirm", "application/json", `{"id":"test","code":7}`, 400},
		{"invalid code", "POST", "/api/pairing/confirm", "application/json", `{"id":"test","code":""}`, 422},
		{"unknown field", "POST", "/api/pairing", "application/json", `{"host":"tv"}`, 400},
		{"trailing JSON", "POST", "/api/pairing", "application/json", `{"ip":"192.168.1.38"}{}`, 400},
		{"content type", "POST", "/api/pairing", "text/plain", "{}", 415},
		{"too large", "POST", "/api/pairing", "application/json", strings.Repeat(" ", 4097), 413},
		{"method", "GET", "/api/key", "", "", 405},
		{"route", "POST", "/other", "", "", 404},
		{"pair with alias", "POST", "/api/pairing", "application/json", `{"ip":"192.168.1.38","alias":"Living room"}`, 201},
		{"rename device", "PATCH", "/api/devices/192.168.1.38", "application/json", `{"alias":"Bedroom"}`, 204},
		{"clear alias", "PATCH", "/api/devices/192.168.1.38", "application/json", `{"alias":""}`, 204},
		{"missing alias", "PATCH", "/api/devices/192.168.1.38", "application/json", `{}`, 400},
		{"list devices", "GET", "/api/devices", "", "", 200},
		{"delete device", "DELETE", "/api/devices/192.168.1.38", "", "", 204},
		{"delete unknown", "DELETE", "/api/devices/192.168.1.39", "", "", 404},
		{"key without device", "POST", "/api/key", "application/json", `{"key":"home"}`, 400},
		{"connect device", "POST", "/api/connect", "application/json", `{"ip":"192.168.1.38"}`, 204},

		{"unpaired", "POST", "/api/key", "application/json", `{"ip":"192.168.1.38","key":"home"}`, 409},
		{"text valid", "POST", "/api/text", "application/json", `{"ip":"192.168.1.38","text":"hello"}`, 204},
		{"text content type", "POST", "/api/text", "text/plain", "{}", 415},
		{"text too large", "POST", "/api/text", "application/json", strings.Repeat(" ", 4097), 413},
		{"text method", "GET", "/api/text", "", "", 405},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
	handler := New(stubRemote{sendTextCalls: &calls, sentText: &sent})
	for _, tc := range []struct {
		name, body string
		status     int
		calls      int
	}{
		{"valid", `{"ip":"192.168.1.38","text":"héllo 👋 世界"}`, 204, 1},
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
				t.Fatalf("SendText calls=%d, want=%d", calls, tc.calls)
			}
			if tc.name == "valid" && sent != "héllo 👋 世界" {
				t.Fatalf("SendText text=%q, want preserved text", sent)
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
		{"ime not supported", remote.ErrIMENotSupported, 409, "ime_not_supported"},
		{"busy", remote.ErrBusy, 409, "busy"},
		{"pairing required", remote.ErrPairingRequired, 409, "pairing_required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			handler := New(stubRemote{sendTextCalls: &calls, sendTextErr: tc.err})
			req := httptest.NewRequest(http.MethodPost, "/api/text", strings.NewReader(`{"ip":"192.168.1.38","text":"hello"}`))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != tc.status {
				t.Fatalf("status=%d, want=%d, body=%s", res.Code, tc.status, res.Body)
			}
			if calls != 1 {
				t.Fatalf("SendText calls=%d, want=1", calls)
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
		name, body              string
		status, sends, replaces int
		wantText                string
	}{
		{"append default", `{"ip":"192.168.1.38","text":"hello"}`, 204, 1, 0, "hello"},
		{"append explicit false", `{"ip":"192.168.1.38","text":"hello","replace":false}`, 204, 1, 0, "hello"},
		{"replace", `{"ip":"192.168.1.38","text":"hello","replace":true}`, 204, 0, 1, "hello"},
		{"clear", `{"ip":"192.168.1.38","text":"","replace":true}`, 204, 0, 1, ""},
		{"empty append rejected", `{"ip":"192.168.1.38","text":""}`, 400, 1, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sends, replaces := 0, 0
			var sent, replaced string
			handler := New(stubRemote{
				sendTextCalls:    &sends,
				sentText:         &sent,
				replaceTextCalls: &replaces,
				replacedText:     &replaced,
			})
			request := httptest.NewRequest(http.MethodPost, "/api/text", strings.NewReader(tc.body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != tc.status {
				t.Fatalf("status=%d, want=%d, body=%s", response.Code, tc.status, response.Body)
			}
			if sends != tc.sends {
				t.Fatalf("SendText calls=%d, want=%d", sends, tc.sends)
			}
			if replaces != tc.replaces {
				t.Fatalf("ReplaceText calls=%d, want=%d", replaces, tc.replaces)
			}
			if tc.replaces == 1 && replaced != tc.wantText {
				t.Fatalf("ReplaceText text=%q, want %q", replaced, tc.wantText)
			}
			if tc.replaces == 0 && sent != tc.wantText {
				t.Fatalf("SendText text=%q, want %q", sent, tc.wantText)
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
		name string
		stub stubRemote
	}{
		{"append", stubRemote{sendTextErr: remote.ErrProtocol}},
		{"replace", stubRemote{replaceTextErr: remote.ErrProtocol}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"ip":"192.168.1.38","text":"` + secret + `"`
			if tc.name == "replace" {
				body += `,"replace":true`
			}
			body += "}"
			request := httptest.NewRequest(http.MethodPost, "/api/text", strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			New(tc.stub).ServeHTTP(response, request)
			if response.Code != http.StatusBadGateway {
				t.Fatalf("status=%d, want=502, body=%s", response.Code, response.Body)
			}
			if strings.Contains(response.Body.String(), secret) {
				t.Fatalf("error body %q echoes the text", response.Body)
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
