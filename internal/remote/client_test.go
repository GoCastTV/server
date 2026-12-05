package remote

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GoCastTV/server/internal/identity"
	p "github.com/GoCastTV/server/internal/remote/protocol"
	"github.com/GoCastTV/server/internal/storage"
	"google.golang.org/protobuf/proto"
)

// The synchronous helpers below run one action through the operation gate so
// tests observe execution errors directly. They are test-only: production
// code admits actions with EnqueueKey and EnqueueText, never by calling these.
func (c *Client) sendKeySync(ctx context.Context, ip netip.Addr, key Key) error {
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

func (c *Client) sendTextSync(ctx context.Context, ip netip.Addr, text string) error {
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

func (c *Client) replaceTextSync(ctx context.Context, ip netip.Addr, text string) error {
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

func listener(t *testing.T, id *identity.Identity, handle func(*tls.Conn, *bufio.Reader) error) uint16 {
	t.Helper()
	l, err := tls.Listen("tcp4", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{id.TLSCertificate}, ClientAuth: tls.RequireAnyClientCert,
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		raw, err := l.Accept()
		if err != nil {
			done <- err
			return
		}
		defer raw.Close()
		conn := raw.(*tls.Conn)
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		done <- handle(conn, bufio.NewReader(conn))
	}()
	t.Cleanup(func() {
		l.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return uint16(l.Addr().(*net.TCPAddr).Port)
}

func TestPairingAndControlAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	clientIdentity, _, err := identity.Ensure(dir)
	if err != nil {
		t.Fatal(err)
	}
	tv, _, err := identity.Ensure(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.New()
	for _, id := range []*identity.Identity{clientIdentity, tv} {
		key := id.Certificate.PublicKey.(*rsa.PublicKey)
		hash.Write(key.N.Bytes())
		hash.Write([]byte{1, 0, 1})
	}
	hash.Write([]byte{0xab, 0xcd})
	secret := hash.Sum(nil)
	code := fmt.Sprintf("%02xabcd", secret[0])
	pairingPort := listener(t, tv, func(conn *tls.Conn, r *bufio.Reader) error {
		encoding := &p.Options_Encoding{Type: p.Options_Encoding_ENCODING_TYPE_HEXADECIMAL.Enum(), SymbolLength: new(uint32(6))}
		steps := []struct {
			request  func(*p.OuterMessage) bool
			response *p.OuterMessage
		}{
			{func(m *p.OuterMessage) bool { return m.GetPairingRequest().GetServiceName() == "atvremote" }, &p.OuterMessage{PairingRequestAck: &p.PairingRequestAck{}}},
			{func(m *p.OuterMessage) bool {
				return m.GetOptions().GetPreferredRole() == p.Options_ROLE_TYPE_INPUT && len(m.GetOptions().GetInputEncodings()) == 1 && proto.Equal(m.GetOptions().GetInputEncodings()[0], encoding)
			}, &p.OuterMessage{Options: &p.Options{OutputEncodings: []*p.Options_Encoding{encoding}}}},
			{func(m *p.OuterMessage) bool {
				return m.GetConfiguration().GetClientRole() == p.Options_ROLE_TYPE_INPUT && proto.Equal(m.GetConfiguration().GetEncoding(), encoding)
			}, &p.OuterMessage{ConfigurationAck: &p.ConfigurationAck{}}},
			{func(m *p.OuterMessage) bool { return bytes.Equal(m.GetSecret().GetSecret(), secret) }, &p.OuterMessage{SecretAck: &p.SecretAck{Secret: secret}}},
		}
		for i, step := range steps {
			var msg p.OuterMessage
			if err := ReadMessage(r, &msg); err != nil {
				return err
			}
			if msg.GetProtocolVersion() != 2 || msg.GetStatus() != p.OuterMessage_STATUS_OK || !step.request(&msg) {
				return fmt.Errorf("unexpected pairing step %d", i)
			}
			step.response.ProtocolVersion = new(uint32(2))
			step.response.Status = p.OuterMessage_STATUS_OK.Enum()
			if err := WriteMessage(conn, step.response); err != nil {
				return err
			}
		}
		return nil
	})
	cfg := Config{Pairing: 5 * time.Second, Connect: time.Second, Handshake: time.Second, Protocol: time.Second, Write: time.Second, Idle: time.Second}
	c, err := New(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.pairingPort = pairingPort
	// The socket simulator is on loopback. Keep the public address validation
	// intact and direct this test through the same negotiation using a local IP.
	ip := netip.MustParseAddr("192.168.1.38")
	// Dial address is overridden through the test client's internal dial route.
	c.testDialIP = netip.MustParseAddr("127.0.0.1")
	ctx, cancel := context.WithCancel(t.Context())
	info, err := c.StartPairing(ctx, ip, new(" Living room "))
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, storage.RegistryFile)); !os.IsNotExist(err) {
		t.Fatalf("device saved before confirmation: %v", err)
	}
	if err := c.ConfirmPairing(t.Context(), info.ID, "invalid"); err != ErrInvalidCode {
		t.Fatalf("invalid code: %v", err)
	}
	if err := c.ConfirmPairing(t.Context(), info.ID, code); err != nil {
		t.Fatal(err)
	}
	c.Close()

	expected := []struct {
		key  Key
		code p.RemoteKeyCode
	}{
		{"up", 19}, {"down", 20}, {"left", 21}, {"right", 22}, {"select", 23},
		{"back", 4}, {"home", 3}, {"power", 26}, {"volume_up", 24}, {"volume_down", 25},
		{"enter", 66},
	}
	seen := make(chan struct{})
	controlPort := listener(t, tv, func(conn *tls.Conn, r *bufio.Reader) error {
		roundTrip := func(msg *p.RemoteMessage) (*p.RemoteMessage, error) {
			if err := WriteMessage(conn, msg); err != nil {
				return nil, err
			}
			var reply p.RemoteMessage
			err := ReadMessage(r, &reply)
			return &reply, err
		}
		reply, err := roundTrip(&p.RemoteMessage{RemoteConfigure: &p.RemoteConfigure{Code1: 99 | 4}})
		if err != nil {
			return err
		}
		if reply.GetRemoteConfigure().GetCode1() != 99|4 {
			return fmt.Errorf("incorrect capabilities")
		}
		reply, err = roundTrip(&p.RemoteMessage{RemoteSetActive: &p.RemoteSetActive{}})
		if err != nil {
			return err
		}
		if reply.GetRemoteSetActive().GetActive() != 99|4 {
			return fmt.Errorf("incorrect active capabilities")
		}
		reply, err = roundTrip(&p.RemoteMessage{RemotePingRequest: &p.RemotePingRequest{Val1: 42}})
		if err != nil {
			return err
		}
		if reply.GetRemotePingResponse().GetVal1() != 42 {
			return fmt.Errorf("incorrect ping response")
		}
		if err := WriteMessage(conn, &p.RemoteMessage{RemoteStart: &p.RemoteStart{}}); err != nil {
			return err
		}
		for _, want := range expected {
			var msg p.RemoteMessage
			if err := ReadMessage(r, &msg); err != nil {
				return err
			}
			key := msg.GetRemoteKeyInject()
			if key.GetKeyCode() != want.code || key.GetDirection() != p.RemoteDirection_SHORT {
				return fmt.Errorf("incorrect key frame for %s", want.key)
			}
		}
		close(seen)
		return nil
	})
	c, err = New(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if devices := c.Devices(); len(devices) != 1 || devices[0].Alias != "Living room" {
		t.Fatalf("reloaded alias: %v", devices)
	}
	c.controlPort, c.testDialIP = controlPort, netip.MustParseAddr("127.0.0.1")
	for _, want := range expected {
		if err := c.sendKeySync(t.Context(), ip, want.key); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-seen:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not receive keys")
	}
}

func TestIndependentDeviceControlAndRemoval(t *testing.T) {
	dir := t.TempDir()
	clientIdentity, _, err := identity.Ensure(dir)
	if err != nil {
		t.Fatal(err)
	}
	firstTV, _, err := identity.Ensure(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	secondTV, _, err := identity.Ensure(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	first := netip.MustParseAddr("192.168.1.38")
	second := netip.MustParseAddr("192.168.1.39")
	clientPin := storage.Pin(clientIdentity.Certificate.RawSubjectPublicKeyInfo)
	now := time.Now().UTC()
	if err := storage.Save(dir, map[netip.Addr]storage.Device{
		first:  {IP: first, ClientPin: clientPin, ServerPin: storage.Pin(firstTV.Certificate.RawSubjectPublicKeyInfo), PairedAt: now},
		second: {IP: second, ClientPin: clientPin, ServerPin: storage.Pin(secondTV.Certificate.RawSubjectPublicKeyInfo), PairedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Connect: time.Second, Handshake: time.Second, Protocol: time.Second, Write: time.Second, Idle: 5 * time.Second}
	c, err := New(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.testDialIP = netip.MustParseAddr("127.0.0.1")

	firstSeen := make(chan struct{})
	c.controlPort = keyListener(t, firstTV, []p.RemoteKeyCode{19}, firstSeen)
	if err := c.sendKeySync(t.Context(), first, "up"); err != nil {
		t.Fatal(err)
	}
	secondSeen := make(chan struct{})
	c.controlPort = keyListener(t, secondTV, []p.RemoteKeyCode{20, 3}, secondSeen)
	if err := c.sendKeySync(t.Context(), second, "down"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetAlias(t.Context(), second, "Bedroom"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteDevice(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	if err := c.sendKeySync(t.Context(), first, "home"); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("forgotten device: %v", err)
	}
	if err := c.sendKeySync(t.Context(), second, "home"); err != nil {
		t.Fatal(err)
	}
	for _, seen := range []chan struct{}{firstSeen, secondSeen} {
		select {
		case <-seen:
		case <-time.After(time.Second):
			t.Fatal("missing key frames")
		}
	}
	remaining, err := storage.Load(dir, clientPin)
	if err != nil || len(remaining) != 1 || remaining[second].IP != second || remaining[second].Alias != "Bedroom" {
		t.Fatalf("persisted devices: %v, %v", remaining, err)
	}
	if err := c.SetAlias(t.Context(), second, "Bedroom\nTV"); !errors.Is(err, ErrInvalidAlias) {
		t.Fatalf("invalid alias returned %v, want %v", err, ErrInvalidAlias)
	}
	if err := c.SetAlias(t.Context(), second, " "); err != nil {
		t.Fatal(err)
	}
	remaining, err = storage.Load(dir, clientPin)
	if err != nil || len(remaining) != 1 || remaining[second].Alias != "" {
		t.Fatalf("after clearing the alias: %v, %v", remaining, err)
	}
}

func keyListener(t *testing.T, tv *identity.Identity, keys []p.RemoteKeyCode, seen chan struct{}) uint16 {
	t.Helper()
	return listener(t, tv, func(conn *tls.Conn, r *bufio.Reader) error {
		for _, step := range []struct {
			message *p.RemoteMessage
			check   func(*p.RemoteMessage) bool
		}{
			{&p.RemoteMessage{RemoteConfigure: &p.RemoteConfigure{Code1: 99}}, func(m *p.RemoteMessage) bool { return m.GetRemoteConfigure().GetCode1() == 99 }},
			{&p.RemoteMessage{RemoteSetActive: &p.RemoteSetActive{}}, func(m *p.RemoteMessage) bool { return m.GetRemoteSetActive().GetActive() == 99 }},
		} {
			if err := WriteMessage(conn, step.message); err != nil {
				return err
			}
			var reply p.RemoteMessage
			if err := ReadMessage(r, &reply); err != nil {
				return err
			}
			if !step.check(&reply) {
				return fmt.Errorf("unexpected negotiation response")
			}
		}
		if err := WriteMessage(conn, &p.RemoteMessage{RemoteStart: &p.RemoteStart{}}); err != nil {
			return err
		}
		for _, key := range keys {
			var msg p.RemoteMessage
			if err := ReadMessage(r, &msg); err != nil {
				return err
			}
			if got := msg.GetRemoteKeyInject().GetKeyCode(); got != key {
				return fmt.Errorf("received key %d, want %d", got, key)
			}
		}
		close(seen)
		// Keep the connection open until the client deletes the device or shuts down.
		if _, err := r.ReadByte(); !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
			return fmt.Errorf("expected control socket closure, got %v", err)
		}
		return nil
	})
}

// textClient returns a client with one saved device and the TV identity whose
// control listener the caller installs on c.controlPort.
func textClient(t *testing.T) (*Client, netip.Addr, *identity.Identity) {
	t.Helper()
	dir := t.TempDir()
	clientIdentity, _, err := identity.Ensure(dir)
	if err != nil {
		t.Fatal(err)
	}
	tv, _, err := identity.Ensure(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ip := netip.MustParseAddr("192.168.1.38")
	pin := storage.Pin(clientIdentity.Certificate.RawSubjectPublicKeyInfo)
	if err := storage.Save(dir, map[netip.Addr]storage.Device{
		ip: {
			IP:        ip,
			ClientPin: pin,
			ServerPin: storage.Pin(tv.Certificate.RawSubjectPublicKeyInfo),
			PairedAt:  time.Now().UTC(),
		},
	}); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Connect: time.Second, Handshake: time.Second, Protocol: time.Second, Write: time.Second, Idle: 5 * time.Second}
	c, err := New(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.testDialIP = netip.MustParseAddr("127.0.0.1")
	return c, ip, tv
}

// imeControl negotiates the given capabilities, feeds beforeStart inbound
// messages, sends RemoteStart and then delegates to serve.
func imeControl(t *testing.T, tv *identity.Identity, offered int32, beforeStart []*p.RemoteMessage, serve func(*tls.Conn, *bufio.Reader) error) uint16 {
	t.Helper()
	return listener(t, tv, func(conn *tls.Conn, r *bufio.Reader) error {
		roundTrip := func(msg *p.RemoteMessage) (*p.RemoteMessage, error) {
			if err := WriteMessage(conn, msg); err != nil {
				return nil, err
			}
			var reply p.RemoteMessage
			err := ReadMessage(r, &reply)
			return &reply, err
		}
		reply, err := roundTrip(&p.RemoteMessage{RemoteConfigure: &p.RemoteConfigure{Code1: offered}})
		if err != nil {
			return err
		}
		if got := reply.GetRemoteConfigure().GetCode1(); got != offered {
			return fmt.Errorf("configure code1 = %d, want %d", got, offered)
		}
		reply, err = roundTrip(&p.RemoteMessage{RemoteSetActive: &p.RemoteSetActive{}})
		if err != nil {
			return err
		}
		if got := reply.GetRemoteSetActive().GetActive(); got != offered {
			return fmt.Errorf("active = %d, want %d", got, offered)
		}
		for _, msg := range beforeStart {
			if err := WriteMessage(conn, msg); err != nil {
				return err
			}
		}
		if err := WriteMessage(conn, &p.RemoteMessage{RemoteStart: &p.RemoteStart{}}); err != nil {
			return err
		}
		return serve(conn, r)
	})
}

func readBatchEdit(t *testing.T, r *bufio.Reader) *p.RemoteImeBatchEdit {
	t.Helper()
	var msg p.RemoteMessage
	if err := ReadMessage(r, &msg); err != nil {
		t.Errorf("read batch edit: %v", err)
		return nil
	}
	return msg.GetRemoteImeBatchEdit()
}

// closeIfOpen closes ch unless it is already closed.
func closeIfOpen(ch chan struct{}) {
	select {
	case <-ch:
	default:
		close(ch)
	}
}

// closeControl shuts down the control session for ip, if any, and waits for its
// read loop to stop. Register it in t.Cleanup before any channel cleanup so the
// channels unblock the simulator first.
func closeControl(t *testing.T, c *Client, ip netip.Addr) {
	t.Helper()
	c.mu.Lock()
	s := c.controls[ip]
	c.mu.Unlock()
	if s == nil {
		return
	}
	s.NetConn().Close()
	<-s.done
}

// waitTextField polls TextStatus until want is satisfied or the test fails.
func waitTextField(t *testing.T, c *Client, ip netip.Addr, want func(TextField) bool) TextField {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		field, err := c.TextStatus(t.Context(), ip)
		if err != nil {
			t.Fatalf("TextStatus: %v", err)
		}
		if want(field) {
			return field
		}
		if time.Now().After(deadline) {
			t.Fatalf("TextStatus did not settle: %+v", field)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSendTextUsesIMECounters(t *testing.T) {
	c, ip, tv := textClient(t)
	seen := make(chan *p.RemoteImeBatchEdit, 1)
	c.controlPort = imeControl(t, tv, 99|4, []*p.RemoteMessage{
		{RemoteImeKeyInject: &p.RemoteImeKeyInject{
			AppInfo:         &p.RemoteAppInfo{Counter: 5},
			TextFieldStatus: &p.RemoteTextFieldStatus{CounterField: 68},
		}},
		{RemoteImeShowRequest: &p.RemoteImeShowRequest{
			RemoteTextFieldStatus: &p.RemoteTextFieldStatus{CounterField: 71},
		}},
	}, func(_ *tls.Conn, r *bufio.Reader) error {
		seen <- readBatchEdit(t, r)
		return nil
	})
	if err := c.sendTextSync(t.Context(), ip, "hola"); err != nil {
		t.Fatal(err)
	}
	edit := <-seen
	if edit == nil {
		t.Fatal("no batch edit received")
	}
	if edit.GetImeCounter() != 5 || edit.GetFieldCounter() != 71 {
		t.Fatalf("counters = %d/%d, want 5/71", edit.GetImeCounter(), edit.GetFieldCounter())
	}
	infos := edit.GetEditInfo()
	if len(infos) != 1 || infos[0].GetInsert() != 1 {
		t.Fatalf("edit info = %v, want one insert", infos)
	}
	status := infos[0].GetTextFieldStatus()
	if status.GetStart() != 4 || status.GetEnd() != 4 || status.GetValue() != "hola" {
		t.Fatalf("status = start %d end %d value %q, want 4/4/\"hola\"", status.GetStart(), status.GetEnd(), status.GetValue())
	}
}

func TestSendTextWithoutIME(t *testing.T) {
	c, ip, tv := textClient(t)
	checked := make(chan error, 1)
	c.controlPort = imeControl(t, tv, 99, nil, func(conn *tls.Conn, r *bufio.Reader) error {
		if err := conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond)); err != nil {
			return err
		}
		var msg p.RemoteMessage
		checked <- ReadMessage(r, &msg)
		return nil
	})
	if err := c.sendTextSync(t.Context(), ip, "hola"); !errors.Is(err, ErrIMENotSupported) {
		t.Fatalf("sendTextSync without IME = %v, want %v", err, ErrIMENotSupported)
	}
	err := <-checked
	if err == nil {
		t.Fatal("sendTextSync sent a message despite ErrIMENotSupported")
	}
	if ne, ok := errors.AsType[net.Error](err); !ok || !ne.Timeout() {
		t.Fatalf("server read = %v, want a timeout", err)
	}
}

func TestSendTextBatchFallback(t *testing.T) {
	c, ip, tv := textClient(t)
	seen := make(chan *p.RemoteImeBatchEdit, 1)
	c.controlPort = imeControl(t, tv, 99|4, []*p.RemoteMessage{
		{RemoteImeBatchEdit: &p.RemoteImeBatchEdit{ImeCounter: 9, FieldCounter: 4}},
	}, func(_ *tls.Conn, r *bufio.Reader) error {
		seen <- readBatchEdit(t, r)
		return nil
	})
	if err := c.sendTextSync(t.Context(), ip, "hola"); err != nil {
		t.Fatal(err)
	}
	edit := <-seen
	if edit == nil {
		t.Fatal("no batch edit received")
	}
	if edit.GetImeCounter() != 9 || edit.GetFieldCounter() != 4 {
		t.Fatalf("counters = %d/%d, want 9/4", edit.GetImeCounter(), edit.GetFieldCounter())
	}
}

func TestSendTextZeroCounters(t *testing.T) {
	c, ip, tv := textClient(t)
	seen := make(chan *p.RemoteImeBatchEdit, 1)
	c.controlPort = imeControl(t, tv, 99|4, []*p.RemoteMessage{
		{RemoteImeKeyInject: &p.RemoteImeKeyInject{AppInfo: &p.RemoteAppInfo{Counter: 0}}},
		{RemoteImeShowRequest: &p.RemoteImeShowRequest{
			RemoteTextFieldStatus: &p.RemoteTextFieldStatus{CounterField: 0},
		}},
		{RemoteImeBatchEdit: &p.RemoteImeBatchEdit{ImeCounter: 7, FieldCounter: 8}},
	}, func(_ *tls.Conn, r *bufio.Reader) error {
		seen <- readBatchEdit(t, r)
		return nil
	})
	if err := c.sendTextSync(t.Context(), ip, "hola"); err != nil {
		t.Fatal(err)
	}
	edit := <-seen
	if edit == nil {
		t.Fatal("no batch edit received")
	}
	// The zero key_inject counter was not received, so the batch edit filled it;
	// the zero show_request counter was received, so the batch edit left it alone.
	if edit.GetImeCounter() != 7 || edit.GetFieldCounter() != 0 {
		t.Fatalf("counters = %d/%d, want 7/0", edit.GetImeCounter(), edit.GetFieldCounter())
	}
}

func TestSendTextResetsCounters(t *testing.T) {
	c, ip, tv := textClient(t)
	first := make(chan *p.RemoteImeBatchEdit, 1)
	c.controlPort = imeControl(t, tv, 99|4, []*p.RemoteMessage{
		{RemoteImeKeyInject: &p.RemoteImeKeyInject{
			AppInfo:         &p.RemoteAppInfo{Counter: 5},
			TextFieldStatus: &p.RemoteTextFieldStatus{CounterField: 68},
		}},
	}, func(_ *tls.Conn, r *bufio.Reader) error {
		first <- readBatchEdit(t, r)
		if _, err := r.ReadByte(); !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
			return fmt.Errorf("expected control socket closure, got %v", err)
		}
		return nil
	})
	if err := c.sendTextSync(t.Context(), ip, "hola"); err != nil {
		t.Fatal(err)
	}
	if edit := <-first; edit == nil || edit.GetImeCounter() != 5 || edit.GetFieldCounter() != 68 {
		t.Fatalf("first counters = %v, want 5/68", edit)
	}

	c.mu.Lock()
	s := c.controls[ip]
	c.mu.Unlock()
	if s == nil {
		t.Fatal("control session missing")
	}
	s.NetConn().Close()
	<-s.done

	second := make(chan *p.RemoteImeBatchEdit, 1)
	c.controlPort = imeControl(t, tv, 99|4, nil, func(_ *tls.Conn, r *bufio.Reader) error {
		second <- readBatchEdit(t, r)
		return nil
	})
	if err := c.sendTextSync(t.Context(), ip, "hola"); err != nil {
		t.Fatal(err)
	}
	edit := <-second
	if edit == nil {
		t.Fatal("no batch edit received after reset")
	}
	if edit.GetImeCounter() != 0 || edit.GetFieldCounter() != 0 {
		t.Fatalf("counters after reset = %d/%d, want 0/0", edit.GetImeCounter(), edit.GetFieldCounter())
	}
}

func TestTextStatusNoSession(t *testing.T) {
	c, ip, _ := textClient(t)
	field, err := c.TextStatus(t.Context(), ip)
	if err != nil {
		t.Fatalf("TextStatus without session: %v", err)
	}
	if field != (TextField{}) {
		t.Fatalf("TextStatus without session = %+v, want zero", field)
	}
	c.mu.Lock()
	_, connected := c.controls[ip]
	c.mu.Unlock()
	if connected {
		t.Fatal("TextStatus opened a control session")
	}
	if _, err := c.TextStatus(t.Context(), netip.MustParseAddr("192.168.1.99")); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("unknown device = %v, want %v", err, ErrDeviceNotFound)
	}
}

func TestTextStatusNoField(t *testing.T) {
	c, ip, tv := textClient(t)
	finish := make(chan struct{})
	c.controlPort = imeControl(t, tv, 99|4, nil, func(*tls.Conn, *bufio.Reader) error {
		<-finish
		return nil
	})
	t.Cleanup(func() { closeControl(t, c, ip) })
	t.Cleanup(func() { closeIfOpen(finish) })
	if err := c.Connect(t.Context(), ip); err != nil {
		t.Fatal(err)
	}
	field, err := c.TextStatus(t.Context(), ip)
	if err != nil {
		t.Fatalf("TextStatus: %v", err)
	}
	if field != (TextField{}) {
		t.Fatalf("TextStatus with no field = %+v, want zero", field)
	}
}

func TestTextFieldEmptyAvailableJSON(t *testing.T) {
	c, ip, tv := textClient(t)
	finish := make(chan struct{})
	c.controlPort = imeControl(t, tv, 99|4, []*p.RemoteMessage{
		{RemoteImeKeyInject: &p.RemoteImeKeyInject{
			TextFieldStatus: &p.RemoteTextFieldStatus{Value: "", Start: 0, End: 0, CounterField: 5},
		}},
	}, func(*tls.Conn, *bufio.Reader) error {
		<-finish
		return nil
	})
	t.Cleanup(func() { closeControl(t, c, ip) })
	t.Cleanup(func() { closeIfOpen(finish) })
	if err := c.Connect(t.Context(), ip); err != nil {
		t.Fatal(err)
	}
	field, err := c.TextStatus(t.Context(), ip)
	if err != nil {
		t.Fatalf("TextStatus: %v", err)
	}
	if !field.Available || field.Text != "" || field.Start != 0 || field.End != 0 {
		t.Fatalf("empty field = %+v, want available/\"\"/0/0", field)
	}
	got, err := json.Marshal(field)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"available":true,"text":"","start":0,"end":0}`
	if string(got) != want {
		t.Fatalf("field JSON = %s, want %s", got, want)
	}
}

func TestTextStatusTracksField(t *testing.T) {
	c, ip, tv := textClient(t)
	showRequest := make(chan struct{})
	finish := make(chan struct{})
	updated := make(chan struct{})
	seen := make(chan *p.RemoteImeBatchEdit, 1)
	c.controlPort = imeControl(t, tv, 99|4, []*p.RemoteMessage{
		{RemoteImeKeyInject: &p.RemoteImeKeyInject{
			AppInfo:         &p.RemoteAppInfo{Counter: 5, AppPackage: "com.google.android.katniss"},
			TextFieldStatus: &p.RemoteTextFieldStatus{Value: "existing", Start: 8, End: 8, CounterField: 68, Label: "Search"},
		}},
	}, func(conn *tls.Conn, r *bufio.Reader) error {
		<-showRequest
		if err := WriteMessage(conn, &p.RemoteMessage{RemoteImeShowRequest: &p.RemoteImeShowRequest{
			RemoteTextFieldStatus: &p.RemoteTextFieldStatus{Value: "updated", Start: 7, End: 7, CounterField: 72, Label: "Search"},
		}}); err != nil {
			return err
		}
		close(updated)
		seen <- readBatchEdit(t, r)
		<-finish
		return nil
	})
	t.Cleanup(func() { closeControl(t, c, ip) })
	t.Cleanup(func() { closeIfOpen(showRequest); closeIfOpen(finish) })
	if err := c.Connect(t.Context(), ip); err != nil {
		t.Fatal(err)
	}
	field, err := c.TextStatus(t.Context(), ip)
	if err != nil {
		t.Fatalf("TextStatus: %v", err)
	}
	if !field.Available || field.Text != "existing" || field.Start != 8 || field.End != 8 || field.Label != "Search" {
		t.Fatalf("initial field = %+v, want existing/8/8/Search", field)
	}

	close(showRequest)
	<-updated
	field = waitTextField(t, c, ip, func(f TextField) bool { return f.Available && f.Text == "updated" })
	if field.Start != 7 || field.End != 7 || field.Label != "Search" {
		t.Fatalf("updated field = %+v, want updated/7/7/Search", field)
	}

	if err := c.replaceTextSync(t.Context(), ip, "new"); err != nil {
		t.Fatal(err)
	}
	edit := <-seen
	if edit == nil {
		t.Fatal("no batch edit received")
	}
	if edit.GetImeCounter() != 5 || edit.GetFieldCounter() != 72 {
		t.Fatalf("counters = %d/%d, want 5/72", edit.GetImeCounter(), edit.GetFieldCounter())
	}
	status := edit.GetEditInfo()[0].GetTextFieldStatus()
	if status.GetStart() != 0 || status.GetEnd() != 7 || status.GetValue() != "new" {
		t.Fatalf("replace status = start %d end %d value %q, want 0/7/\"new\"", status.GetStart(), status.GetEnd(), status.GetValue())
	}
	close(finish)
}

func TestTextFieldAppChangeInvalidates(t *testing.T) {
	c, ip, tv := textClient(t)
	invalidate := make(chan struct{})
	reenable := make(chan struct{})
	finish := make(chan struct{})
	invalidated := make(chan struct{})
	reenabled := make(chan struct{})
	c.controlPort = imeControl(t, tv, 99|4, []*p.RemoteMessage{
		{RemoteImeKeyInject: &p.RemoteImeKeyInject{
			AppInfo:         &p.RemoteAppInfo{Counter: 5, AppPackage: "com.google.android.katniss"},
			TextFieldStatus: &p.RemoteTextFieldStatus{Value: "existing", Start: 8, End: 8, CounterField: 68, Label: "Search"},
		}},
	}, func(conn *tls.Conn, r *bufio.Reader) error {
		<-invalidate
		if err := WriteMessage(conn, &p.RemoteMessage{RemoteImeKeyInject: &p.RemoteImeKeyInject{
			AppInfo: &p.RemoteAppInfo{Counter: 6, AppPackage: "com.other.player"},
		}}); err != nil {
			return err
		}
		close(invalidated)
		<-reenable
		if err := WriteMessage(conn, &p.RemoteMessage{RemoteImeShowRequest: &p.RemoteImeShowRequest{
			RemoteTextFieldStatus: &p.RemoteTextFieldStatus{Value: "updated", Start: 7, End: 7, CounterField: 69, Label: "Search"},
		}}); err != nil {
			return err
		}
		close(reenabled)
		<-finish
		return nil
	})
	t.Cleanup(func() { closeControl(t, c, ip) })
	t.Cleanup(func() {
		for _, ch := range []chan struct{}{invalidate, reenable, finish} {
			closeIfOpen(ch)
		}
	})
	if err := c.Connect(t.Context(), ip); err != nil {
		t.Fatal(err)
	}
	field, err := c.TextStatus(t.Context(), ip)
	if err != nil || !field.Available || field.Text != "existing" {
		t.Fatalf("initial field = %+v, %v; want available existing", field, err)
	}
	close(invalidate)
	<-invalidated
	waitTextField(t, c, ip, func(f TextField) bool { return !f.Available })
	close(reenable)
	<-reenabled
	field = waitTextField(t, c, ip, func(f TextField) bool { return f.Available && f.Text == "updated" })
	if field.Start != 7 || field.End != 7 {
		t.Fatalf("re-enabled field = %+v, want updated/7/7", field)
	}
	close(finish)
}

func TestTextFieldAppChangeKeepsSameMessageStatus(t *testing.T) {
	c, ip, tv := textClient(t)
	change := make(chan struct{})
	finish := make(chan struct{})
	changed := make(chan struct{})
	c.controlPort = imeControl(t, tv, 99|4, []*p.RemoteMessage{
		{RemoteImeKeyInject: &p.RemoteImeKeyInject{
			AppInfo:         &p.RemoteAppInfo{Counter: 5, AppPackage: "com.google.android.katniss"},
			TextFieldStatus: &p.RemoteTextFieldStatus{Value: "existing", Start: 8, End: 8, CounterField: 68},
		}},
	}, func(conn *tls.Conn, r *bufio.Reader) error {
		<-change
		if err := WriteMessage(conn, &p.RemoteMessage{RemoteImeKeyInject: &p.RemoteImeKeyInject{
			AppInfo:         &p.RemoteAppInfo{Counter: 6, AppPackage: "com.other.player"},
			TextFieldStatus: &p.RemoteTextFieldStatus{Value: "next", Start: 4, End: 4, CounterField: 70, Label: "Search"},
		}}); err != nil {
			return err
		}
		close(changed)
		<-finish
		return nil
	})
	t.Cleanup(func() { closeControl(t, c, ip) })
	t.Cleanup(func() { closeIfOpen(change); closeIfOpen(finish) })
	if err := c.Connect(t.Context(), ip); err != nil {
		t.Fatal(err)
	}
	close(change)
	<-changed
	field := waitTextField(t, c, ip, func(f TextField) bool { return f.Available && f.Text == "next" })
	if field.Start != 4 || field.End != 4 || field.Label != "Search" {
		t.Fatalf("same-message field = %+v, want next/4/4/Search", field)
	}
	close(finish)
}

func TestReplaceText(t *testing.T) {
	c, ip, tv := textClient(t)
	seen := make(chan *p.RemoteImeBatchEdit, 1)
	c.controlPort = imeControl(t, tv, 99|4, []*p.RemoteMessage{
		{RemoteImeKeyInject: &p.RemoteImeKeyInject{
			AppInfo:         &p.RemoteAppInfo{Counter: 5},
			TextFieldStatus: &p.RemoteTextFieldStatus{Value: "existing", Start: 8, End: 8, CounterField: 68},
		}},
	}, func(_ *tls.Conn, r *bufio.Reader) error {
		seen <- readBatchEdit(t, r)
		return nil
	})
	if err := c.replaceTextSync(t.Context(), ip, "new"); err != nil {
		t.Fatal(err)
	}
	edit := <-seen
	if edit == nil {
		t.Fatal("no batch edit received")
	}
	if edit.GetImeCounter() != 5 || edit.GetFieldCounter() != 68 {
		t.Fatalf("counters = %d/%d, want 5/68", edit.GetImeCounter(), edit.GetFieldCounter())
	}
	infos := edit.GetEditInfo()
	if len(infos) != 1 || infos[0].GetInsert() != 1 {
		t.Fatalf("edit info = %v, want one insert", infos)
	}
	status := infos[0].GetTextFieldStatus()
	if status.GetStart() != 0 || status.GetEnd() != 8 || status.GetValue() != "new" {
		t.Fatalf("status = start %d end %d value %q, want 0/8/\"new\"", status.GetStart(), status.GetEnd(), status.GetValue())
	}
}

func TestReplaceTextClear(t *testing.T) {
	c, ip, tv := textClient(t)
	seen := make(chan *p.RemoteImeBatchEdit, 1)
	c.controlPort = imeControl(t, tv, 99|4, []*p.RemoteMessage{
		{RemoteImeKeyInject: &p.RemoteImeKeyInject{
			TextFieldStatus: &p.RemoteTextFieldStatus{Value: "existing", Start: 8, End: 8, CounterField: 68},
		}},
	}, func(_ *tls.Conn, r *bufio.Reader) error {
		seen <- readBatchEdit(t, r)
		return nil
	})
	if err := c.replaceTextSync(t.Context(), ip, ""); err != nil {
		t.Fatal(err)
	}
	edit := <-seen
	if edit == nil {
		t.Fatal("no batch edit received")
	}
	status := edit.GetEditInfo()[0].GetTextFieldStatus()
	if status.GetStart() != 0 || status.GetEnd() != 8 || status.GetValue() != "" {
		t.Fatalf("clear status = start %d end %d value %q, want 0/8/\"\"", status.GetStart(), status.GetEnd(), status.GetValue())
	}
}

func TestReplaceTextFallsBackToAppend(t *testing.T) {
	c, ip, tv := textClient(t)
	seen := make(chan *p.RemoteImeBatchEdit, 1)
	c.controlPort = imeControl(t, tv, 99|4, nil, func(_ *tls.Conn, r *bufio.Reader) error {
		seen <- readBatchEdit(t, r)
		return nil
	})
	if err := c.replaceTextSync(t.Context(), ip, "new"); err != nil {
		t.Fatal(err)
	}
	edit := <-seen
	if edit == nil {
		t.Fatal("no batch edit received")
	}
	status := edit.GetEditInfo()[0].GetTextFieldStatus()
	if status.GetStart() != 3 || status.GetEnd() != 3 || status.GetValue() != "new" {
		t.Fatalf("append status = start %d end %d value %q, want 3/3/\"new\"", status.GetStart(), status.GetEnd(), status.GetValue())
	}
}

func TestReplaceTextEmptyInvalid(t *testing.T) {
	tests := []struct {
		name     string
		messages []*p.RemoteMessage
	}{
		{"unknown field", nil},
		{"empty known field", []*p.RemoteMessage{
			{RemoteImeKeyInject: &p.RemoteImeKeyInject{
				TextFieldStatus: &p.RemoteTextFieldStatus{CounterField: 5},
			}},
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c, ip, tv := textClient(t)
			finish := make(chan struct{})
			c.controlPort = imeControl(t, tv, 99|4, test.messages, func(*tls.Conn, *bufio.Reader) error {
				<-finish
				return nil
			})
			t.Cleanup(func() { closeControl(t, c, ip) })
			t.Cleanup(func() { closeIfOpen(finish) })
			if err := c.replaceTextSync(t.Context(), ip, ""); !errors.Is(err, ErrInvalidText) {
				t.Fatalf("replaceTextSync empty = %v, want %v", err, ErrInvalidText)
			}
		})
	}
}

func TestReplaceTextRejectsWhitespace(t *testing.T) {
	c, ip, _ := textClient(t)
	if err := c.replaceTextSync(t.Context(), ip, "   "); !errors.Is(err, ErrInvalidText) {
		t.Fatalf("replaceTextSync spaces = %v, want %v", err, ErrInvalidText)
	}
	c.mu.Lock()
	_, connected := c.controls[ip]
	c.mu.Unlock()
	if connected {
		t.Fatal("replaceTextSync opened a control session before rejecting the text")
	}
}

func TestReplaceTextInvalidFieldFallsBack(t *testing.T) {
	tests := []struct {
		name   string
		status *p.RemoteTextFieldStatus
	}{
		{"newline", &p.RemoteTextFieldStatus{Value: "a\nb", Start: 1, End: 1}},
		{"tab", &p.RemoteTextFieldStatus{Value: "a\tb", Start: 1, End: 1}},
		{"control", &p.RemoteTextFieldStatus{Value: "a\x00b", Start: 1, End: 1}},
		{"line separator", &p.RemoteTextFieldStatus{Value: "a\u2028b", Start: 1, End: 1}},
		{"too long", &p.RemoteTextFieldStatus{Value: strings.Repeat("a", maxEditableFieldBytes+1), Start: 0, End: maxEditableFieldBytes + 1}},
		{"end beyond value", &p.RemoteTextFieldStatus{Value: "ab", Start: 0, End: 3}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c, ip, tv := textClient(t)
			seen := make(chan *p.RemoteImeBatchEdit, 1)
			c.controlPort = imeControl(t, tv, 99|4, []*p.RemoteMessage{
				{RemoteImeKeyInject: &p.RemoteImeKeyInject{TextFieldStatus: test.status}},
			}, func(_ *tls.Conn, r *bufio.Reader) error {
				seen <- readBatchEdit(t, r)
				return nil
			})
			if err := c.replaceTextSync(t.Context(), ip, "new"); err != nil {
				t.Fatal(err)
			}
			edit := <-seen
			if edit == nil {
				t.Fatal("no batch edit received")
			}
			status := edit.GetEditInfo()[0].GetTextFieldStatus()
			if status.GetStart() != 3 || status.GetEnd() != 3 || status.GetValue() != "new" {
				t.Fatalf("append status = start %d end %d value %q, want 3/3/\"new\"", status.GetStart(), status.GetEnd(), status.GetValue())
			}
			field, err := c.TextStatus(t.Context(), ip)
			if err != nil {
				t.Fatalf("TextStatus: %v", err)
			}
			if field.Available {
				t.Fatalf("invalid field reported available: %+v", field)
			}
		})
	}
}
