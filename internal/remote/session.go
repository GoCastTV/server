package remote

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	p "github.com/GoCastTV/server/internal/remote/protocol"
	"github.com/GoCastTV/server/internal/storage"
)

type Key string

var keyCodes = map[Key]p.RemoteKeyCode{
	"up": 19, "down": 20, "left": 21, "right": 22, "select": 23,
	"back": 4, "home": 3, "power": 26, "volume_up": 24, "volume_down": 25,
	"enter": 66,
}

const (
	capabilityPing   int32 = 1
	capabilityKey    int32 = 2
	capabilityIME    int32 = 4
	capabilityPower  int32 = 32
	capabilityVolume int32 = 64
)

// maxEditableFieldBytes bounds the focused field we are willing to replace.
// The protocol carries no truncation flag, so anything larger is treated as
// unavailable and replace falls back to append.
const maxEditableFieldBytes = 4096

type controlSession struct {
	*connection
	ready, done                    chan struct{}
	write                          sync.Mutex
	imeMu                          sync.Mutex
	imeCounter, fieldCounter       int32
	hasIMECounter, hasFieldCounter bool
	capabilities                   int32
	fieldValue                     string
	fieldStart, fieldEnd           int32
	fieldLabel, fieldApp           string
	fieldKnown                     bool
	err                            error // published by closing done
}

func (c *Client) SendKey(ctx context.Context, ip netip.Addr, key Key) error {
	if _, ok := keyCodes[key]; !ok {
		return ErrInvalidKey
	}
	ctx, end, err := c.begin(ctx)
	if err != nil {
		return err
	}
	defer end()
	return c.sendKeyLocked(ctx, ip, key)
}

// sendKeyLocked sends a key while the caller holds the operation gate. It does
// not reacquire the gate; callers outside the package must go through SendKey
// or the queue worker.
func (c *Client) sendKeyLocked(ctx context.Context, ip netip.Addr, key Key) error {
	code := keyCodes[key]
	s, err := c.ensureControl(ctx, ip)
	if err != nil {
		return err
	}
	err = s.send(ctx, c.cfg.Write, &p.RemoteMessage{RemoteKeyInject: &p.RemoteKeyInject{
		KeyCode: code, Direction: p.RemoteDirection_SHORT,
	}})
	if err != nil {
		s.NetConn().Close()
		<-s.done
		if errors.Is(s.err, ErrPairingRequired) {
			return s.err
		}
		return c.controlError(ip, err)
	}
	return nil
}

// Connect verifies the control channel without sending a key.
func (c *Client) Connect(ctx context.Context, ip netip.Addr) error {
	ctx, end, err := c.begin(ctx)
	if err != nil {
		return err
	}
	defer end()
	_, err = c.ensureControl(ctx, ip)
	return err
}

func (c *Client) ensureControl(ctx context.Context, ip netip.Addr) (*controlSession, error) {
	var err error
	c.mu.Lock()
	s := c.controls[ip]
	d, exists := c.devices[ip]
	pairing, rejected := c.pair != nil && c.pair.ip == ip, c.rejected[ip]
	c.mu.Unlock()
	if pairing {
		return nil, ErrPairingInProgress
	}
	if !exists {
		return nil, ErrDeviceNotFound
	}
	if rejected {
		return nil, ErrPairingRequired
	}
	if s == nil {
		s, err = c.openControl(ctx, &d)
		if err != nil {
			return nil, err
		}
	}
	select {
	case <-s.done:
		return nil, s.err
	default:
	}
	return s, nil
}

func (c *Client) controlError(ip netip.Addr, err error) error {
	err = classify(err)
	if errors.Is(err, ErrPairingRequired) {
		c.mu.Lock()
		c.rejected[ip] = true
		c.mu.Unlock()
	}
	return err
}

func (c *Client) openControl(ctx context.Context, d *storage.Device) (*controlSession, error) {
	conn, err := c.dial(ctx, d.IP, c.controlPort, d.ServerPin)
	if err != nil {
		return nil, c.controlError(d.IP, err)
	}
	s := &controlSession{connection: conn, ready: make(chan struct{}), done: make(chan struct{})}
	c.mu.Lock()
	c.controls[d.IP] = s
	c.mu.Unlock()
	negotiate, cancel := context.WithTimeout(ctx, c.cfg.Protocol)
	defer cancel()
	c.workers.Go(func() {
		err := s.run(negotiate, c.ctx, c.cfg)
		c.report("control", d.IP, err)
		s.NetConn().Close()
		s.err = c.controlError(d.IP, err)
		c.mu.Lock()
		if c.controls[d.IP] == s {
			delete(c.controls, d.IP)
		}
		c.mu.Unlock()
		close(s.done)
	})
	select {
	case <-s.ready:
		return s, nil
	case <-s.done:
		return nil, s.err
	case <-negotiate.Done():
		s.NetConn().Close()
		<-s.done
		if errors.Is(s.err, ErrPairingRequired) {
			return nil, s.err
		}
		return nil, classify(negotiate.Err())
	}
}

func (s *controlSession) send(ctx context.Context, timeout time.Duration, msg *p.RemoteMessage) error {
	s.write.Lock()
	defer s.write.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok {
		deadline = minTime(deadline, d)
	}
	if err := s.SetWriteDeadline(deadline); err != nil {
		return err
	}
	return WriteMessage(s.Conn, msg)
}

func (s *controlSession) run(negotiate, life context.Context, cfg Config) error {
	const requested = capabilityPing | capabilityKey | capabilityIME | capabilityPower | capabilityVolume
	var active int32
	configured, activated, ready := false, false, false
	for {
		ctx := life
		deadline := time.Now().Add(cfg.Idle)
		if !ready {
			ctx = negotiate
			deadline, _ = negotiate.Deadline()
		}
		if err := s.SetReadDeadline(deadline); err != nil {
			return err
		}
		var msg p.RemoteMessage
		if err := ReadMessage(s.reader, &msg); err != nil {
			return err
		}
		var reply *p.RemoteMessage
		switch {
		case msg.RemoteError != nil:
			return ErrProtocol
		case msg.RemotePingRequest != nil:
			reply = &p.RemoteMessage{RemotePingResponse: &p.RemotePingResponse{Val1: msg.RemotePingRequest.Val1}}
		case msg.RemoteConfigure != nil:
			if configured {
				return ErrProtocol
			}
			configured = true
			active = msg.RemoteConfigure.Code1 & requested
			s.capabilities = active
			slog.Debug("remote capabilities", "offered", msg.RemoteConfigure.Code1, "active", active)
			if active&capabilityKey == 0 {
				return fmt.Errorf("%w: key capability unavailable", ErrProtocol)
			}
			reply = &p.RemoteMessage{RemoteConfigure: &p.RemoteConfigure{Code1: active, DeviceInfo: &p.RemoteDeviceInfo{
				Unknown1: 1, Unknown2: "1", PackageName: "atvremote", AppVersion: "1.0.0",
			}}}
		case msg.RemoteSetActive != nil:
			if !configured {
				return ErrProtocol
			}
			activated = true
			reply = &p.RemoteMessage{RemoteSetActive: &p.RemoteSetActive{Active: active}}
		case msg.RemoteStart != nil:
			if !activated {
				return ErrProtocol
			}
			if !ready {
				ready = true
				close(s.ready)
			}
		case msg.RemoteImeKeyInject != nil:
			inject := msg.RemoteImeKeyInject
			s.imeMu.Lock()
			field := inject.GetTextFieldStatus()
			if app := inject.GetAppInfo(); app != nil {
				if pkg := app.GetAppPackage(); pkg != "" && pkg != s.fieldApp {
					s.fieldApp = pkg
					// A status in this same message is authoritative and will
					// win over the app-change invalidation below.
					if field == nil {
						s.invalidateFieldLocked()
					}
				}
				s.imeCounter = app.GetCounter()
				// Zero key_inject counter means "not received" (batch fallback
				// allowed); show_request always marks field counter received,
				// even at zero. Matches androidtvremote2@5c907c6.
				s.hasIMECounter = s.imeCounter != 0
			}
			if field != nil {
				s.setFieldLocked(field)
				s.fieldCounter = field.GetCounterField()
				s.hasFieldCounter = s.fieldCounter != 0
			}
			s.imeMu.Unlock()
		case msg.RemoteImeShowRequest != nil:
			if field := msg.RemoteImeShowRequest.GetRemoteTextFieldStatus(); field != nil {
				s.imeMu.Lock()
				s.setFieldLocked(field)
				s.fieldCounter = field.GetCounterField()
				s.hasFieldCounter = true
				s.imeMu.Unlock()
			}
		case msg.RemoteImeBatchEdit != nil:
			s.imeMu.Lock()
			if !s.hasIMECounter {
				s.imeCounter = msg.RemoteImeBatchEdit.GetImeCounter()
			}
			if !s.hasFieldCounter {
				s.fieldCounter = msg.RemoteImeBatchEdit.GetFieldCounter()
			}
			s.imeMu.Unlock()
		}
		if reply != nil {
			if err := s.send(ctx, cfg.Write, reply); err != nil {
				return err
			}
		}
	}
}

// capabilities is written before close(s.ready) and read only after receiving
// from ready, so it needs no extra lock. Do not move the write after ready.
func (s *controlSession) supportsIME() bool {
	return s.capabilities&capabilityIME != 0
}

// setFieldLocked replaces the stored field when the reported value is safe to
// fully replace. The caller must hold imeMu.
func (s *controlSession) setFieldLocked(status *p.RemoteTextFieldStatus) {
	if status == nil {
		return
	}
	value, start, end := status.GetValue(), status.GetStart(), status.GetEnd()
	if !editableField(value, start, end) {
		s.invalidateFieldLocked()
		return
	}
	s.fieldValue, s.fieldStart, s.fieldEnd = value, start, end
	s.fieldLabel = status.GetLabel()
	s.fieldKnown = true
}

// invalidateFieldLocked drops the stored field. The caller must hold imeMu.
// fieldApp is kept so the next message for the same app does not invalidate.
func (s *controlSession) invalidateFieldLocked() {
	s.fieldValue, s.fieldStart, s.fieldEnd = "", 0, 0
	s.fieldLabel = ""
	s.fieldKnown = false
}

// editableField reports whether value can be replaced as a whole. Valid UTF-8,
// no control characters or line/paragraph separators, at most 4096 bytes, and
// coherent rune-based start/end bounds.
func editableField(value string, start, end int32) bool {
	if !utf8.ValidString(value) || len(value) > maxEditableFieldBytes {
		return false
	}
	if start < 0 || end < start || end > int32(utf8.RuneCountInString(value)) {
		return false
	}
	return !strings.ContainsFunc(value, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	})
}

// TextField is the focused text field reported by the TV. Text is transient,
// LAN-only state; it is never logged or persisted. The TV decides what it
// reports, so no password or masked-field heuristic is applied here.
type TextField struct {
	Available bool   `json:"available"`
	Text      string `json:"text"`
	Start     int32  `json:"start"`
	End       int32  `json:"end"`
	Label     string `json:"label,omitempty"`
}

// TextStatus returns the focused field of an existing control session without
// connecting. A missing device is ErrDeviceNotFound; a missing session or an
// unknown or unsafe field returns the zero TextField.
func (c *Client) TextStatus(ctx context.Context, ip netip.Addr) (TextField, error) {
	if err := ctx.Err(); err != nil {
		return TextField{}, err
	}
	c.mu.Lock()
	_, exists := c.devices[ip]
	s := c.controls[ip]
	c.mu.Unlock()
	if !exists {
		return TextField{}, ErrDeviceNotFound
	}
	if s == nil {
		return TextField{}, nil
	}
	s.imeMu.Lock()
	defer s.imeMu.Unlock()
	if !s.fieldKnown {
		return TextField{}, nil
	}
	return TextField{
		Available: true,
		Text:      s.fieldValue,
		Start:     s.fieldStart,
		End:       s.fieldEnd,
		Label:     s.fieldLabel,
	}, nil
}
