package remote

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"unicode"
	"unicode/utf8"

	p "github.com/lucasmenendez/gocast-tv/internal/remote/protocol"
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

func textMessage(text string, imeCounter, fieldCounter int32) *p.RemoteMessage {
	position := int32(utf8.RuneCountInString(text))
	return &p.RemoteMessage{RemoteImeBatchEdit: &p.RemoteImeBatchEdit{
		ImeCounter:   imeCounter,
		FieldCounter: fieldCounter,
		EditInfo: []*p.RemoteEditInfo{{
			Insert: 1,
			TextFieldStatus: &p.RemoteImeObject{
				Start: position,
				End:   position,
				Value: text,
			},
		}},
	}}
}
