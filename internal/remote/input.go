package remote

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"unicode"
	"unicode/utf8"

	p "github.com/GoCastTV/server/internal/remote/protocol"
)

func (c *Client) SendText(ctx context.Context, ip netip.Addr, text string) error {
	if err := validateText(text); err != nil {
		return err
	}
	ctx, end, err := c.begin(ctx)
	if err != nil {
		return err
	}
	defer end()
	return c.sendTextLocked(ctx, ip, text)
}

// sendTextLocked sends text while the caller holds the operation gate. It does
// not reacquire the gate; callers outside the package must go through SendText
// or the queue worker.
func (c *Client) sendTextLocked(ctx context.Context, ip netip.Addr, text string) error {
	s, err := c.ensureControl(ctx, ip)
	if err != nil {
		return err
	}
	if !s.supportsIME() {
		return ErrIMENotSupported
	}
	s.imeMu.Lock()
	ime, field := s.imeCounter, s.fieldCounter
	s.imeMu.Unlock()
	if err := s.send(ctx, c.cfg.Write, textMessage(text, ime, field)); err != nil {
		s.NetConn().Close()
		<-s.done
		if errors.Is(s.err, ErrPairingRequired) {
			return s.err
		}
		return c.controlError(ip, err)
	}
	return nil
}

// ReplaceText replaces the whole focused field. An empty text clears a known
// non-empty field; with no known field it appends instead.
func (c *Client) ReplaceText(ctx context.Context, ip netip.Addr, text string) error {
	if err := validateReplace(text); err != nil {
		return err
	}
	ctx, end, err := c.begin(ctx)
	if err != nil {
		return err
	}
	defer end()
	return c.replaceTextLocked(ctx, ip, text)
}

// replaceTextLocked replaces the focused field while the caller holds the
// operation gate. It does not reacquire the gate; callers outside the package
// must go through ReplaceText or the queue worker.
func (c *Client) replaceTextLocked(ctx context.Context, ip netip.Addr, text string) error {
	s, err := c.ensureControl(ctx, ip)
	if err != nil {
		return err
	}
	if !s.supportsIME() {
		return ErrIMENotSupported
	}
	s.imeMu.Lock()
	ime, field := s.imeCounter, s.fieldCounter
	known, value := s.fieldKnown, s.fieldValue
	s.imeMu.Unlock()
	if text == "" && (!known || value == "") {
		return ErrInvalidText
	}
	var msg *p.RemoteMessage
	if known {
		msg = textMessageRange(0, int32(utf8.RuneCountInString(value)), text, ime, field)
	} else {
		msg = textMessage(text, ime, field)
	}
	if err := s.send(ctx, c.cfg.Write, msg); err != nil {
		s.NetConn().Close()
		<-s.done
		if errors.Is(s.err, ErrPairingRequired) {
			return s.err
		}
		return c.controlError(ip, err)
	}
	return nil
}

func validateText(text string) error {
	if !utf8.ValidString(text) || strings.TrimSpace(text) == "" {
		return ErrInvalidText
	}
	if strings.ContainsFunc(text, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	}) {
		return ErrInvalidText
	}
	return nil
}

// validateReplace allows empty text so a known field can be cleared, but
// rejects whitespace-only, control-character and invalid UTF-8 input.
func validateReplace(text string) error {
	if !utf8.ValidString(text) {
		return ErrInvalidText
	}
	if strings.ContainsFunc(text, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	}) {
		return ErrInvalidText
	}
	if text != "" && strings.TrimSpace(text) == "" {
		return ErrInvalidText
	}
	return nil
}

func textMessage(text string, imeCounter, fieldCounter int32) *p.RemoteMessage {
	position := int32(utf8.RuneCountInString(text))
	return textMessageRange(position, position, text, imeCounter, fieldCounter)
}

func textMessageRange(start, end int32, text string, imeCounter, fieldCounter int32) *p.RemoteMessage {
	return &p.RemoteMessage{RemoteImeBatchEdit: &p.RemoteImeBatchEdit{
		ImeCounter:   imeCounter,
		FieldCounter: fieldCounter,
		EditInfo: []*p.RemoteEditInfo{{
			Insert: 1,
			TextFieldStatus: &p.RemoteImeObject{
				Start: start,
				End:   end,
				Value: text,
			},
		}},
	}}
}
