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

type stubRemote struct{}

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
