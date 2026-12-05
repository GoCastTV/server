package remote

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/netip"
	"slices"
	"time"

	"google.golang.org/protobuf/reflect/protoreflect"

	p "github.com/GoCastTV/server/internal/remote/protocol"
	"github.com/GoCastTV/server/internal/storage"
)

type PairingInfo struct {
	ID        string
	ExpiresAt time.Time
}

type pairingSession struct {
	alias        string
	replaceAlias bool
	*connection
	PairingInfo
	ip         netip.Addr
	timer      *time.Timer
	attempts   int
	confirming bool
}

func (c *Client) StartPairing(ctx context.Context, ip netip.Addr, alias *string) (PairingInfo, error) {
	if !ip.Is4() || !ip.IsPrivate() {
		return PairingInfo{}, ErrInvalidIP
	}
	var name string
	if alias != nil {
		var err error
		name, err = normalizeAlias(*alias)
		if err != nil {
			return PairingInfo{}, err
		}
	}
	ctx, end, err := c.begin(ctx)
	if err != nil {
		return PairingInfo{}, err
	}
	defer end()
	c.mu.Lock()
	if c.pair != nil {
		c.mu.Unlock()
		return PairingInfo{}, ErrPairingInProgress
	}
	s := &pairingSession{ip: ip, alias: name, replaceAlias: alias != nil}
	c.pair = s
	// Pairing replaces the device session, so actions admitted for the old
	// generation must not reach the new one. The bump is not undone if pairing
	// fails later.
	if _, ok := c.devices[ip]; ok {
		c.generations[ip] = c.newGenerationLocked()
	}
	control := c.controls[ip]
	if control != nil {
		control.NetConn().Close()
	}
	c.mu.Unlock()
	if control != nil {
		<-control.done
	}

	ready := false
	defer func() {
		if !ready {
			c.mu.Lock()
			c.finishPairLocked(s)
			c.mu.Unlock()
		}
	}()
	conn, err := c.dial(ctx, ip, c.pairingPort, "")
	if err != nil {
		return PairingInfo{}, err
	}
	s.connection = conn
	release := conn.bind(ctx, time.Now().Add(c.cfg.Protocol))
	err = s.negotiate()
	release()
	if err != nil {
		c.report("pairing negotiation", ip, err)
		return PairingInfo{}, classify(err)
	}
	if ctx.Err() != nil {
		return PairingInfo{}, classify(ctx.Err())
	}

	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return PairingInfo{}, err
	}
	c.mu.Lock()
	s.PairingInfo = PairingInfo{hex.EncodeToString(token[:]), time.Now().Add(c.cfg.Pairing)}
	c.workers.Add(1)
	s.timer = time.AfterFunc(c.cfg.Pairing, func() {
		defer c.workers.Done()
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.pair == s && !s.confirming {
			c.expired = s.ID
			c.finishPairLocked(s)
		}
	})
	c.mu.Unlock()
	ready = true
	return s.PairingInfo, nil
}

func (c *Client) finishPairLocked(s *pairingSession) {
	if s.timer != nil && s.timer.Stop() {
		c.workers.Done()
	}
	if s.connection != nil {
		s.NetConn().Close()
	}
	c.pair = nil
}

func (s *pairingSession) exchange(msg *p.OuterMessage) (*p.OuterMessage, error) {
	msg.ProtocolVersion = new(uint32(2))
	msg.Status = p.OuterMessage_STATUS_OK.Enum()
	if err := WriteMessage(s.Conn, msg); err != nil {
		return nil, err
	}
	var reply p.OuterMessage
	if err := ReadMessage(s.reader, &reply); err != nil {
		return nil, err
	}
	if reply.GetProtocolVersion() != 2 || reply.GetStatus() != p.OuterMessage_STATUS_OK {
		return nil, fmt.Errorf("%w: Polo status %d, version %d", ErrProtocol, reply.GetStatus(), reply.GetProtocolVersion())
	}
	fields := 0
	reply.ProtoReflect().Range(func(_ protoreflect.FieldDescriptor, _ protoreflect.Value) bool { fields++; return true })
	if fields != 3 {
		return nil, ErrProtocol
	}
	return &reply, nil
}

func (s *pairingSession) negotiate() error {
	reply, err := s.exchange(&p.OuterMessage{PairingRequest: &p.PairingRequest{ServiceName: new("atvremote"), ClientName: new("Chromecast Remote POC")}})
	if err != nil {
		return err
	}
	if reply.PairingRequestAck == nil {
		return ErrProtocol
	}
	hexType := p.Options_Encoding_ENCODING_TYPE_HEXADECIMAL
	input := p.Options_ROLE_TYPE_INPUT
	encoding := &p.Options_Encoding{Type: hexType.Enum(), SymbolLength: new(uint32(6))}
	reply, err = s.exchange(&p.OuterMessage{Options: &p.Options{PreferredRole: input.Enum(), InputEncodings: []*p.Options_Encoding{encoding}}})
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(reply.GetOptions().GetOutputEncodings(), func(e *p.Options_Encoding) bool {
		return e.GetType() == hexType && e.GetSymbolLength() == 6
	}) {
		return fmt.Errorf("%w: no compatible hex encoding", ErrProtocol)
	}
	reply, err = s.exchange(&p.OuterMessage{Configuration: &p.Configuration{ClientRole: input.Enum(), Encoding: encoding}})
	if err != nil {
		return err
	}
	if reply.ConfigurationAck == nil {
		return ErrProtocol
	}
	return nil
}

func (c *Client) ConfirmPairing(ctx context.Context, id, code string) error {
	ctx, end, err := c.begin(ctx)
	if err != nil {
		return err
	}
	defer end()
	c.mu.Lock()
	s := c.pair
	if s == nil || s.ID != id {
		expired := c.expired != "" && c.expired == id
		c.mu.Unlock()
		if expired {
			return ErrSessionExpired
		}
		return ErrSessionNotFound
	}
	if !time.Now().Before(s.ExpiresAt) {
		c.expired = s.ID
		c.finishPairLocked(s)
		c.mu.Unlock()
		return ErrSessionExpired
	}
	leaf := s.ConnectionState().PeerCertificates[0]
	secret, err := PairingSecret(c.identity.Certificate.PublicKey.(*rsa.PublicKey), leaf.PublicKey.(*rsa.PublicKey), code)
	if err != nil {
		s.attempts++
		if s.attempts >= 5 {
			c.finishPairLocked(s)
		}
		c.mu.Unlock()
		return err
	}
	s.confirming = true
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.finishPairLocked(s); c.mu.Unlock() }()
	release := s.bind(ctx, minTime(s.ExpiresAt, time.Now().Add(c.cfg.Protocol)))
	defer release()
	reply, err := s.exchange(&p.OuterMessage{Secret: &p.Secret{Secret: secret}})
	if err != nil {
		return classify(err)
	}
	if len(reply.GetSecretAck().GetSecret()) != sha256.Size {
		return ErrProtocol
	}
	d := storage.Device{IP: s.ip, ServerPin: storage.Pin(leaf.RawSubjectPublicKeyInfo), ClientPin: c.clientPin, PairedAt: time.Now().UTC()}
	c.mu.Lock()
	devices := maps.Clone(c.devices)
	c.mu.Unlock()
	d.Alias = s.alias
	if !s.replaceAlias {
		d.Alias = devices[d.IP].Alias
	}
	devices[d.IP] = d
	if err := storage.Save(c.dir, devices); err != nil {
		return fmt.Errorf("%w: %w", ErrStorage, err)
	}
	c.mu.Lock()
	c.devices = devices
	delete(c.rejected, d.IP)
	c.generations[d.IP] = c.newGenerationLocked()
	c.mu.Unlock()
	return nil
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func PairingSecret(client, server *rsa.PublicKey, code string) ([]byte, error) {
	for _, key := range []*rsa.PublicKey{client, server} {
		if key == nil || key.N == nil || key.N.Sign() <= 0 || key.E <= 0 {
			return nil, errors.New("invalid pairing public key")
		}
	}
	if len(code) != 6 {
		return nil, ErrInvalidCode
	}
	raw, err := hex.DecodeString(code)
	if err != nil {
		return nil, ErrInvalidCode
	}
	hash := sha256.New()
	for _, key := range []*rsa.PublicKey{client, server} {
		hash.Write(key.N.Bytes())
		hash.Write(big.NewInt(int64(key.E)).Bytes())
	}
	hash.Write(raw[1:])
	secret := hash.Sum(nil)
	if secret[0] != raw[0] {
		return nil, ErrInvalidCode
	}
	return secret, nil
}
