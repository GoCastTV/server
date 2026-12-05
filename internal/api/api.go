package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/GoCastTV/server/internal/discovery"
	"github.com/GoCastTV/server/internal/remote"
)

type Remote interface {
	StartPairing(context.Context, netip.Addr, *string) (remote.PairingInfo, error)
	ConfirmPairing(context.Context, string, string) error
	EnqueueKey(context.Context, netip.Addr, remote.Key) error
	EnqueueText(context.Context, netip.Addr, string, bool) error
	TextStatus(context.Context, netip.Addr) (remote.TextField, error)
	Connect(context.Context, netip.Addr) error
	Devices() []remote.DeviceStatus
	DeleteDevice(context.Context, netip.Addr) error
	SetAlias(context.Context, netip.Addr, string) error
}

type failure struct {
	status        int
	code, message string
}

var failures = map[error]failure{
	remote.ErrInvalidAlias:      {400, "invalid_alias", "Alias must be at most 48 characters and contain no control characters"},
	remote.ErrDeviceNotFound:    {404, "device_not_found", "Chromecast is not registered"},
	remote.ErrInvalidIP:         {400, "invalid_ip", "Expected a private IPv4 address"},
	remote.ErrInvalidKey:        {400, "invalid_key", "Unsupported key"},
	remote.ErrInvalidText:       {400, "invalid_text", "Text must be non-empty, single-line and contain no control characters"},
	remote.ErrIMENotSupported:   {409, "ime_not_supported", "Device does not support text input"},
	remote.ErrSessionNotFound:   {404, "pairing_session_not_found", "Pairing session not found"},
	remote.ErrPairingInProgress: {409, "pairing_in_progress", "Pairing in progress"},
	remote.ErrPairingRequired:   {409, "pairing_required", "Device must be paired before sending commands"},
	remote.ErrBusy:              {409, "busy", "Another operation is in progress"},
	remote.ErrSessionExpired:    {410, "pairing_session_expired", "Pairing session expired"},
	remote.ErrInvalidCode:       {422, "invalid_pairing_code", "Invalid pairing code"},
	remote.ErrQueueFull:         {429, "queue_full", "Action queue is full; retry after pending actions run"},
	remote.ErrStorage:           {500, "storage_error", "Could not save paired device"},
	remote.ErrProtocol:          {502, "protocol_error", "Unexpected device protocol response"},
	remote.ErrIdentityChanged:   {502, "device_identity_changed", "Device public key changed"},
	remote.ErrUnavailable:       {503, "device_unavailable", "Device unavailable"},
	remote.ErrTimeout:           {504, "device_timeout", "Device did not respond in time"},
}

func New(client Remote) http.Handler {
	return newHandler(client, discovery.Discover)
}

func newHandler(client Remote, discover func(context.Context) ([]discovery.Device, error)) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/discover", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		devices, err := discover(r.Context())
		if err != nil {
			slog.Warn("discovery failed", "error", err)
			writeFailure(w, failure{503, "discovery_unavailable", "Local device discovery is unavailable"})
			return
		}
		paired := make(map[netip.Addr]bool)
		for _, device := range client.Devices() {
			paired[device.IP] = true
		}
		type result struct {
			discovery.Device
			Paired bool `json:"paired"`
		}
		results := make([]result, 0, len(devices))
		for _, device := range devices {
			results = append(results, result{Device: device, Paired: paired[device.IP]})
		}
		jsonResponse(w, 200, results)
	})
	mux.HandleFunc("POST /api/pairing", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			IP    *string `json:"ip"`
			Alias *string `json:"alias"`
		}
		if !decode(w, r, &input) {
			return
		}
		if input.IP == nil {
			invalid(w)
			return
		}
		ip, ok := deviceIP(w, *input.IP)
		if !ok {
			return
		}
		info, err := client.StartPairing(r.Context(), ip, input.Alias)
		if err != nil {
			WriteError(w, err)
			return
		}
		jsonResponse(w, 201, map[string]any{"id": info.ID, "expires_in": max(0, int((time.Until(info.ExpiresAt)+time.Second-1)/time.Second))})
	})
	mux.HandleFunc("POST /api/pairing/confirm", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			ID   string  `json:"id"`
			Code *string `json:"code"`
		}
		if !decode(w, r, &input) {
			return
		}
		if input.ID == "" || input.Code == nil {
			invalid(w)
			return
		}
		if err := client.ConfirmPairing(r.Context(), input.ID, *input.Code); err != nil {
			WriteError(w, err)
			return
		}
		w.WriteHeader(204)
	})
	mux.HandleFunc("POST /api/key", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			IP  *string     `json:"ip"`
			Key *remote.Key `json:"key"`
		}
		if !decode(w, r, &input) {
			return
		}
		if input.IP == nil || input.Key == nil {
			invalid(w)
			return
		}
		ip, ok := deviceIP(w, *input.IP)
		if !ok {
			return
		}
		if err := client.EnqueueKey(r.Context(), ip, *input.Key); err != nil {
			WriteError(w, err)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("POST /api/text", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			IP      *string `json:"ip"`
			Text    *string `json:"text"`
			Replace bool    `json:"replace"`
		}
		if !decodeText(w, r, &input) {
			return
		}
		if input.IP == nil || input.Text == nil {
			invalid(w)
			return
		}
		ip, ok := deviceIP(w, *input.IP)
		if !ok {
			return
		}
		if err := client.EnqueueText(r.Context(), ip, *input.Text, input.Replace); err != nil {
			WriteError(w, err)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("GET /api/text/{ip}", func(w http.ResponseWriter, r *http.Request) {
		ip, ok := deviceIP(w, r.PathValue("ip"))
		if !ok {
			return
		}
		status, err := client.TextStatus(r.Context(), ip)
		if err != nil {
			WriteError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		jsonResponse(w, http.StatusOK, status)
	})
	mux.HandleFunc("GET /api/devices", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		jsonResponse(w, 200, client.Devices())
	})
	mux.HandleFunc("DELETE /api/devices/{ip}", func(w http.ResponseWriter, r *http.Request) {
		ip, ok := deviceIP(w, r.PathValue("ip"))
		if !ok {
			return
		}
		if err := client.DeleteDevice(r.Context(), ip); err != nil {
			WriteError(w, err)
			return
		}
		w.WriteHeader(204)
	})
	mux.HandleFunc("PATCH /api/devices/{ip}", func(w http.ResponseWriter, r *http.Request) {
		ip, ok := deviceIP(w, r.PathValue("ip"))
		if !ok {
			return
		}
		var input struct {
			Alias *string `json:"alias"`
		}
		if !decode(w, r, &input) {
			return
		}
		if input.Alias == nil {
			invalid(w)
			return
		}
		if err := client.SetAlias(r.Context(), ip, *input.Alias); err != nil {
			WriteError(w, err)
			return
		}
		w.WriteHeader(204)
	})
	mux.HandleFunc("POST /api/connect", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			IP *string `json:"ip"`
		}
		if !decode(w, r, &input) {
			return
		}
		if input.IP == nil {
			invalid(w)
			return
		}
		ip, ok := deviceIP(w, *input.IP)
		if !ok {
			return
		}
		if err := client.Connect(r.Context(), ip); err != nil {
			WriteError(w, err)
			return
		}
		w.WriteHeader(204)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var method string
		switch r.URL.Path {
		case "/api/pairing", "/api/pairing/confirm", "/api/key", "/api/text", "/api/connect":
			method = http.MethodPost
		case "/api/devices", "/api/discover":
			method = http.MethodGet
		default:
			if ip, ok := strings.CutPrefix(r.URL.Path, "/api/devices/"); ok && ip != "" && !strings.Contains(ip, "/") {
				method = http.MethodDelete
				if r.Method == http.MethodPatch {
					method = http.MethodPatch
				}
			}
			if ip, ok := strings.CutPrefix(r.URL.Path, "/api/text/"); ok && ip != "" && !strings.Contains(ip, "/") {
				method = http.MethodGet
			}
		}
		if method == "" {
			writeFailure(w, failure{404, "not_found", "Route not found"})
			return
		}
		if r.Method != method {
			if method == http.MethodDelete {
				w.Header().Set("Allow", "DELETE, PATCH")
			} else {
				w.Header().Set("Allow", method)
			}
			writeFailure(w, failure{405, "method_not_allowed", "Method not allowed"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}

func deviceIP(w http.ResponseWriter, input string) (netip.Addr, bool) {
	ip, err := netip.ParseAddr(input)
	if err != nil || !ip.Is4() || !ip.IsPrivate() {
		WriteError(w, remote.ErrInvalidIP)
		return netip.Addr{}, false
	}
	return ip, true
}

func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	body, ok := readBody(w, r)
	if !ok {
		return false
	}
	return decodeBody(w, body, dst)
}

// decodeText is decode plus a raw UTF-8 check. The check runs on the HTTP body
// bytes before JSON decoding so non-UTF-8 input is rejected as ErrInvalidText
// instead of reaching the decoder. Unpaired JSON surrogate escapes inside an
// otherwise valid body are still replaced with U+FFFD by encoding/json.
func decodeText(w http.ResponseWriter, r *http.Request, dst any) bool {
	body, ok := readBody(w, r)
	if !ok {
		return false
	}
	if !utf8.Valid(body) {
		WriteError(w, remote.ErrInvalidText)
		return false
	}
	return decodeBody(w, body, dst)
}

func readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		writeFailure(w, failure{415, "unsupported_media_type", "Expected application/json"})
		return nil, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			writeFailure(w, failure{413, "request_too_large", "Maximum request body is 4 KiB"})
		} else {
			invalid(w)
		}
		return nil, false
	}
	return body, true
}

func decodeBody(w http.ResponseWriter, body []byte, dst any) bool {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(dst) != nil || decoder.Decode(new(any)) != io.EOF {
		invalid(w)
		return false
	}
	return true
}

func invalid(w http.ResponseWriter) {
	writeFailure(w, failure{400, "invalid_request", "Invalid request body"})
}

func WriteError(w http.ResponseWriter, err error) {
	for sentinel, f := range failures {
		if errors.Is(err, sentinel) {
			writeFailure(w, f)
			return
		}
	}
	writeFailure(w, failure{500, "internal_error", "Internal server error"})
}

func writeFailure(w http.ResponseWriter, f failure) {
	jsonResponse(w, f.status, map[string]string{"error": f.code, "message": f.message})
}

func jsonResponse(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}
