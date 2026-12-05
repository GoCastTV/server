package remote

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lucasmenendez/gocast-tv/internal/identity"
	p "github.com/lucasmenendez/gocast-tv/internal/remote/protocol"
	"github.com/lucasmenendez/gocast-tv/internal/storage"
	"google.golang.org/protobuf/proto"
)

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
		if err := c.SendKey(t.Context(), ip, want.key); err != nil {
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
	if err := c.SendKey(t.Context(), first, "up"); err != nil {
		t.Fatal(err)
	}
	secondSeen := make(chan struct{})
	c.controlPort = keyListener(t, secondTV, []p.RemoteKeyCode{20, 3}, secondSeen)
	if err := c.SendKey(t.Context(), second, "down"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetAlias(t.Context(), second, "Bedroom"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteDevice(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	if err := c.SendKey(t.Context(), first, "home"); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("forgotten device: %v", err)
	}
	if err := c.SendKey(t.Context(), second, "home"); err != nil {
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
	if err := c.SendText(t.Context(), ip, "hola"); err != nil {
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
	if err := c.SendText(t.Context(), ip, "hola"); !errors.Is(err, ErrIMENotSupported) {
		t.Fatalf("SendText without IME = %v, want %v", err, ErrIMENotSupported)
	}
	err := <-checked
	if err == nil {
		t.Fatal("SendText sent a message despite ErrIMENotSupported")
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
	if err := c.SendText(t.Context(), ip, "hola"); err != nil {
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
	if err := c.SendText(t.Context(), ip, "hola"); err != nil {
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
	if err := c.SendText(t.Context(), ip, "hola"); err != nil {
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
	if err := c.SendText(t.Context(), ip, "hola"); err != nil {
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
