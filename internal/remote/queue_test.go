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
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GoCastTV/server/internal/identity"
	p "github.com/GoCastTV/server/internal/remote/protocol"
	"github.com/GoCastTV/server/internal/storage"
	"google.golang.org/protobuf/proto"
)

var (
	queueIP1 = netip.MustParseAddr("192.168.1.38")
	queueIP2 = netip.MustParseAddr("192.168.1.39")
	queueIP3 = netip.MustParseAddr("192.168.1.40")
)

func queueConfig() Config {
	return Config{
		Pairing: 5 * time.Second, Connect: time.Second, Handshake: time.Second,
		Protocol: time.Second, Write: time.Second, Idle: 5 * time.Second,
		QueueCapacity: 8, ActionTTL: 30 * time.Second,
	}
}

// queueClientDir builds a client whose devices all trust tv. The returned
// directory holds the client identity and registry.
func queueClientDir(t *testing.T, cfg Config, dir string, ips ...netip.Addr) (*Client, *identity.Identity) {
	t.Helper()
	clientIdentity, _, err := identity.Ensure(dir)
	if err != nil {
		t.Fatal(err)
	}
	tv, _, err := identity.Ensure(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pin := storage.Pin(clientIdentity.Certificate.RawSubjectPublicKeyInfo)
	devices := make(map[netip.Addr]storage.Device, len(ips))
	for _, ip := range ips {
		devices[ip] = storage.Device{
			IP:        ip,
			ClientPin: pin,
			ServerPin: storage.Pin(tv.Certificate.RawSubjectPublicKeyInfo),
			PairedAt:  time.Now().UTC(),
		}
	}
	if err := storage.Save(dir, devices); err != nil {
		t.Fatal(err)
	}
	c, err := New(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	c.testDialIP = netip.MustParseAddr("127.0.0.1")
	return c, tv
}

func queueClient(t *testing.T, cfg Config, ips ...netip.Addr) (*Client, *identity.Identity) {
	t.Helper()
	return queueClientDir(t, cfg, t.TempDir(), ips...)
}

// controlFrame is one inbound frame observed by a fake control server.
type controlFrame struct {
	conn int
	key  p.RemoteKeyCode
	edit *p.RemoteImeBatchEdit
}

// hubHandle owns a fake control listener. close stops the listener and waits
// for every handler; it is idempotent and safe to call from tests and from
// t.Cleanup.
type hubHandle struct {
	ln        net.Listener
	wg        sync.WaitGroup
	mu        sync.Mutex
	next      int
	stopped   chan struct{}
	closeOnce sync.Once
}

// close shuts the listener down and blocks until every accepted handler has
// returned. The permanent accept-loop count keeps the WaitGroup counter above
// zero until the listener is closed, so handler Add calls never race with Wait.
func (h *hubHandle) close() {
	h.closeOnce.Do(func() {
		h.ln.Close()
		h.wg.Wait()
		close(h.stopped)
	})
}

// hub accepts any number of control connections and numbers them in accept
// order. The returned handle's stopped channel is closed exactly once, after
// the listener is closed and every handler returned.
func hub(t *testing.T, tv *identity.Identity, handle func(int, *tls.Conn, *bufio.Reader) error) (uint16, *hubHandle) {
	t.Helper()
	l, err := tls.Listen("tcp4", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{tv.TLSCertificate}, ClientAuth: tls.RequireAnyClientCert,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := &hubHandle{ln: l, stopped: make(chan struct{})}
	h.wg.Add(1) // permanent count for the accept loop
	go func() {
		defer h.wg.Done()
		for {
			raw, err := l.Accept()
			if err != nil {
				return
			}
			h.mu.Lock()
			id := h.next
			h.next++
			h.mu.Unlock()
			h.wg.Add(1)
			go func() {
				defer h.wg.Done()
				defer raw.Close()
				conn := raw.(*tls.Conn)
				conn.SetDeadline(time.Now().Add(10 * time.Second))
				if err := handle(id, conn, bufio.NewReader(conn)); err != nil {
					t.Error(err)
				}
			}()
		}
	}()
	t.Cleanup(h.close)
	return uint16(l.Addr().(*net.TCPAddr).Port), h
}

func negotiateControl(conn *tls.Conn, r *bufio.Reader, offered int32) error {
	for _, step := range []struct {
		message *p.RemoteMessage
		check   func(*p.RemoteMessage) bool
	}{
		{&p.RemoteMessage{RemoteConfigure: &p.RemoteConfigure{Code1: offered}}, func(m *p.RemoteMessage) bool { return m.GetRemoteConfigure().GetCode1() == offered }},
		{&p.RemoteMessage{RemoteSetActive: &p.RemoteSetActive{}}, func(m *p.RemoteMessage) bool { return m.GetRemoteSetActive().GetActive() == offered }},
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
	return nil
}

func startControl(conn *tls.Conn) error {
	return WriteMessage(conn, &p.RemoteMessage{RemoteStart: &p.RemoteStart{}})
}

// serveControl negotiates, optionally feeds beforeStart messages, starts the
// session and then records every key or batch-edit frame until the connection
// closes.
func serveControl(seen chan<- controlFrame, offered int32, beforeStart []*p.RemoteMessage) func(int, *tls.Conn, *bufio.Reader) error {
	return func(id int, conn *tls.Conn, r *bufio.Reader) error {
		if err := negotiateControl(conn, r, offered); err != nil {
			return err
		}
		for _, msg := range beforeStart {
			if err := WriteMessage(conn, msg); err != nil {
				return err
			}
		}
		if err := startControl(conn); err != nil {
			return err
		}
		for {
			var msg p.RemoteMessage
			err := ReadMessage(r, &msg)
			if err != nil {
				if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
					return nil
				}
				return err
			}
			if key := msg.GetRemoteKeyInject(); key != nil {
				seen <- controlFrame{conn: id, key: key.GetKeyCode()}
				continue
			}
			if edit := msg.GetRemoteImeBatchEdit(); edit != nil {
				seen <- controlFrame{conn: id, edit: edit}
				continue
			}
			return fmt.Errorf("unexpected control frame")
		}
	}
}

func waitFrame(t *testing.T, seen <-chan controlFrame) controlFrame {
	t.Helper()
	select {
	case f := <-seen:
		return f
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for a control frame")
		return controlFrame{}
	}
}

func drainControls(seen <-chan controlFrame) []controlFrame {
	var out []controlFrame
	for {
		select {
		case f := <-seen:
			out = append(out, f)
		default:
			return out
		}
	}
}

func generationOf(t *testing.T, c *Client, ip netip.Addr) uint64 {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.generations[ip]
}

func pairingSecretFor(t *testing.T, c *Client, tv *identity.Identity) ([]byte, string) {
	t.Helper()
	hash := sha256.New()
	for _, id := range []*identity.Identity{c.identity, tv} {
		key := id.Certificate.PublicKey.(*rsa.PublicKey)
		hash.Write(key.N.Bytes())
		hash.Write([]byte{1, 0, 1})
	}
	hash.Write([]byte{0xab, 0xcd})
	secret := hash.Sum(nil)
	return secret, fmt.Sprintf("%02xabcd", secret[0])
}

// pairingServer answers the four pairing exchange steps, including the secret.
func pairingServer(t *testing.T, tv *identity.Identity, secret []byte) uint16 {
	t.Helper()
	return listener(t, tv, func(conn *tls.Conn, r *bufio.Reader) error {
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
}

func TestEnqueueKeyFIFO(t *testing.T) {
	c, tv := queueClient(t, queueConfig(), queueIP1)
	defer c.Close()
	seen := make(chan controlFrame, 8)
	port, h := hub(t, tv, serveControl(seen, 99|4, nil))
	c.controlPort = port
	for _, key := range []Key{"up", "down", "select"} {
		if err := c.EnqueueKey(t.Context(), queueIP1, key); err != nil {
			t.Fatalf("EnqueueKey(%s) = %v", key, err)
		}
	}
	for i, want := range []p.RemoteKeyCode{19, 20, 23} {
		got := waitFrame(t, seen)
		if got.key != want {
			t.Fatalf("frame %d = %d, want %d", i, got.key, want)
		}
	}
	closeControl(t, c, queueIP1)
	h.close()
	if extra := drainControls(seen); len(extra) != 0 {
		t.Fatalf("extra frames after three keys: %v", extra)
	}
}

func TestEnqueueMultipleProducersAndIPs(t *testing.T) {
	c, tv := queueClient(t, queueConfig(), queueIP1, queueIP2)
	defer c.Close()
	seen := make(chan controlFrame, 16)
	port, h := hub(t, tv, serveControl(seen, 99|4, nil))
	c.controlPort = port

	var wg sync.WaitGroup
	wg.Go(func() {
		for _, key := range []Key{"up", "down", "left"} {
			if err := c.EnqueueKey(t.Context(), queueIP1, key); err != nil {
				t.Errorf("producer 1: %v", err)
				return
			}
		}
	})
	wg.Go(func() {
		for _, key := range []Key{"home", "back", "power"} {
			if err := c.EnqueueKey(t.Context(), queueIP2, key); err != nil {
				t.Errorf("producer 2: %v", err)
				return
			}
		}
	})
	wg.Wait()

	first := map[int][]p.RemoteKeyCode{}
	for range 6 {
		f := waitFrame(t, seen)
		first[f.conn] = append(first[f.conn], f.key)
	}
	wantA := []p.RemoteKeyCode{19, 20, 21}
	wantB := []p.RemoteKeyCode{3, 4, 26}
	if !slicesEqual(first[0], wantA) && !slicesEqual(first[0], wantB) {
		t.Fatalf("connection 0 sequence = %v, want %v or %v", first[0], wantA, wantB)
	}
	other := wantB
	if slicesEqual(first[0], wantB) {
		other = wantA
	}
	if !slicesEqual(first[1], other) {
		t.Fatalf("connection 1 sequence = %v, want %v", first[1], other)
	}
	closeControl(t, c, queueIP1)
	closeControl(t, c, queueIP2)
	h.close()
	if extra := drainControls(seen); len(extra) != 0 {
		t.Fatalf("extra frames: %v", extra)
	}
}

func slicesEqual(a, b []p.RemoteKeyCode) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestEnqueueSingleWorkerSerializes(t *testing.T) {
	c, tv := queueClient(t, queueConfig(), queueIP1, queueIP2)
	defer c.Close()
	releaseA := make(chan struct{})
	seen := make(chan controlFrame, 8)
	port, h := hub(t, tv, func(id int, conn *tls.Conn, r *bufio.Reader) error {
		if id == 0 {
			// Never answer the TLS handshake: the worker stays in flight.
			<-releaseA
			return nil
		}
		return serveControl(seen, 99|4, nil)(id, conn, r)
	})
	t.Cleanup(func() { closeIfOpen(releaseA) })
	c.controlPort = port

	if err := c.EnqueueKey(t.Context(), queueIP1, "up"); err != nil {
		t.Fatal(err)
	}
	// The worker is now blocked in device 1's handshake. Device 2 waits.
	if err := c.EnqueueKey(t.Context(), queueIP2, "home"); err != nil {
		t.Fatal(err)
	}
	select {
	case f := <-seen:
		t.Fatalf("worker executed device 2 while device 1 was in flight: %v", f)
	default:
	}
	close(releaseA)
	f := waitFrame(t, seen)
	if f.key != 3 {
		t.Fatalf("device 2 key = %d, want 3", f.key)
	}
	if extra := drainControls(seen); len(extra) != 0 {
		t.Fatalf("unexpected frames: %v", extra)
	}
	closeControl(t, c, queueIP2)
	h.close()
}

func TestEnqueueQueueFull(t *testing.T) {
	cfg := queueConfig()
	cfg.QueueCapacity = 1
	c, tv := queueClient(t, cfg, queueIP1, queueIP2)
	defer c.Close()
	release := make(chan struct{})
	started := make(chan struct{})
	var once sync.Once
	seen := make(chan controlFrame, 4)
	port, h := hub(t, tv, func(id int, conn *tls.Conn, r *bufio.Reader) error {
		if id == 0 {
			// Signal that the worker dequeued the first action and started it,
			// then block in the handshake so the action stays off the channel.
			once.Do(func() { close(started) })
			<-release
			return nil
		}
		return serveControl(seen, 99|4, nil)(id, conn, r)
	})
	t.Cleanup(func() { closeIfOpen(release) })
	c.controlPort = port
	if err := c.EnqueueKey(t.Context(), queueIP1, "up"); err != nil {
		t.Fatalf("first enqueue = %v", err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not start the first action")
	}
	if err := c.EnqueueKey(t.Context(), queueIP2, "down"); err != nil {
		t.Fatalf("second enqueue = %v", err)
	}
	if err := c.EnqueueKey(t.Context(), queueIP2, "select"); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("third enqueue = %v, want ErrQueueFull", err)
	}
	if got := len(c.actions); got != 1 {
		t.Fatalf("queued actions = %d, want 1", got)
	}
	close(release)
	// The blocked action fails and invalidates only its own device; the queued
	// action for the other device still runs.
	f := waitFrame(t, seen)
	if f.key != 20 {
		t.Fatalf("key = %d, want 20", f.key)
	}
	closeControl(t, c, queueIP2)
	h.close()
	if extra := drainControls(seen); len(extra) != 0 {
		t.Fatalf("extra frames: %v", extra)
	}
}

func TestEnqueueAdminHoldsGate(t *testing.T) {
	c, tv := queueClient(t, queueConfig(), queueIP1)
	defer c.Close()
	seen := make(chan controlFrame, 4)
	var conns atomic.Int32
	port, h := hub(t, tv, func(id int, conn *tls.Conn, r *bufio.Reader) error {
		conns.Add(1)
		return serveControl(seen, 99|4, nil)(id, conn, r)
	})
	c.controlPort = port
	_, end, err := c.begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var release sync.Once
	defer release.Do(end)
	if err := c.EnqueueKey(t.Context(), queueIP1, "up"); err != nil {
		t.Fatal(err)
	}
	if got := conns.Load(); got != 0 {
		t.Fatalf("worker opened %d sessions while the gate was held, want 0", got)
	}
	release.Do(end)
	f := waitFrame(t, seen)
	if f.key != 19 {
		t.Fatalf("key = %d, want 19", f.key)
	}
	closeControl(t, c, queueIP1)
	h.close()
	if extra := drainControls(seen); len(extra) != 0 {
		t.Fatalf("unexpected frames: %v", extra)
	}
}

func TestEnqueueTTLWaitingForGate(t *testing.T) {
	cfg := queueConfig()
	cfg.ActionTTL = 150 * time.Millisecond
	c, tv := queueClient(t, cfg, queueIP1)
	defer c.Close()
	var conns atomic.Int32
	sink := make(chan controlFrame, 4)
	port, _ := hub(t, tv, func(id int, conn *tls.Conn, r *bufio.Reader) error {
		conns.Add(1)
		return serveControl(sink, 99|4, nil)(id, conn, r)
	})
	c.controlPort = port
	_, end, err := c.begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var release sync.Once
	defer release.Do(end)
	gen := generationOf(t, c, queueIP1)
	if err := c.EnqueueKey(t.Context(), queueIP1, "up"); err != nil {
		t.Fatal(err)
	}
	// Wait past the absolute TTL while the gate stays held.
	time.Sleep(300 * time.Millisecond)
	release.Do(end)
	// A sentinel behind the expired action proves the worker processed it.
	if err := c.EnqueueKey(t.Context(), queueIP1, "down"); err != nil {
		t.Fatal(err)
	}
	f := waitFrame(t, sink)
	if f.key != 20 {
		t.Fatalf("sentinel key = %d, want 20", f.key)
	}
	if got := generationOf(t, c, queueIP1); got == gen {
		t.Fatal("expired action did not invalidate the generation")
	}
	if got := conns.Load(); got != 1 {
		t.Fatalf("sessions opened = %d, want 1 (only the sentinel)", got)
	}
}

func TestEnqueueTTLDuringHandshake(t *testing.T) {
	cfg := queueConfig()
	cfg.ActionTTL = 150 * time.Millisecond
	cfg.Handshake = 5 * time.Second
	c, tv := queueClient(t, cfg, queueIP1)
	defer c.Close()
	release := make(chan struct{})
	var conns atomic.Int32
	port, h := hub(t, tv, func(id int, conn *tls.Conn, r *bufio.Reader) error {
		conns.Add(1)
		<-release
		return nil
	})
	t.Cleanup(func() { closeIfOpen(release) })
	c.controlPort = port
	gen := generationOf(t, c, queueIP1)
	if err := c.EnqueueKey(t.Context(), queueIP1, "up"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	close(release)
	h.close()
	if got := conns.Load(); got != 1 {
		t.Fatalf("connections = %d, want 1", got)
	}
	if got := generationOf(t, c, queueIP1); got == gen {
		t.Fatal("handshake that outlived the TTL did not invalidate the generation")
	}
}

func TestEnqueueTTLInQueue(t *testing.T) {
	cfg := queueConfig()
	cfg.ActionTTL = 150 * time.Millisecond
	c, tv := queueClient(t, cfg, queueIP1, queueIP2, queueIP3)
	defer c.Close()
	releaseA := make(chan struct{})
	seen := make(chan controlFrame, 8)
	port, h := hub(t, tv, func(id int, conn *tls.Conn, r *bufio.Reader) error {
		if id == 0 {
			<-releaseA
			return nil
		}
		return serveControl(seen, 99|4, nil)(id, conn, r)
	})
	t.Cleanup(func() { closeIfOpen(releaseA) })
	c.controlPort = port

	if err := c.EnqueueKey(t.Context(), queueIP1, "up"); err != nil {
		t.Fatal(err)
	}
	genB := generationOf(t, c, queueIP2)
	if err := c.EnqueueKey(t.Context(), queueIP2, "down"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	// The sentinel is enqueued after the expired action but before the worker
	// can reach it, so its own TTL is still fresh.
	if err := c.EnqueueKey(t.Context(), queueIP3, "left"); err != nil {
		t.Fatal(err)
	}
	close(releaseA)
	f := waitFrame(t, seen)
	if f.key != 21 {
		t.Fatalf("sentinel key = %d, want 21", f.key)
	}
	if got := generationOf(t, c, queueIP2); got == genB {
		t.Fatal("expired queued action did not invalidate its generation")
	}
	closeControl(t, c, queueIP3)
	h.close()
	if extra := drainControls(seen); len(extra) != 0 {
		t.Fatalf("unexpected frames: %v", extra)
	}
}

func TestEnqueuePairingRejectsIP(t *testing.T) {
	c, tv := queueClient(t, queueConfig(), queueIP1, queueIP2)
	defer c.Close()
	seen := make(chan controlFrame, 4)
	port, h := hub(t, tv, serveControl(seen, 99|4, nil))
	c.controlPort = port
	_, end, err := c.begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var release sync.Once
	defer release.Do(end)
	c.mu.Lock()
	c.pair = &pairingSession{ip: queueIP1}
	c.mu.Unlock()

	if err := c.EnqueueKey(t.Context(), queueIP1, "up"); !errors.Is(err, ErrPairingInProgress) {
		t.Fatalf("enqueue during pairing = %v, want ErrPairingInProgress", err)
	}
	if err := c.EnqueueKey(t.Context(), queueIP2, "down"); err != nil {
		t.Fatalf("enqueue for the other device = %v", err)
	}
	release.Do(end)
	f := waitFrame(t, seen)
	if f.key != 20 {
		t.Fatalf("key = %d, want 20", f.key)
	}
	closeControl(t, c, queueIP2)
	h.close()
	if extra := drainControls(seen); len(extra) != 0 {
		t.Fatalf("unexpected frames: %v", extra)
	}
}

func TestEnqueueDeleteRePairInvalidatesQueuedAction(t *testing.T) {
	c, tv := queueClient(t, queueConfig(), queueIP1, queueIP2)
	defer c.Close()
	var conns atomic.Int32
	seen := make(chan controlFrame, 4)
	port, h := hub(t, tv, func(id int, conn *tls.Conn, r *bufio.Reader) error {
		conns.Add(1)
		return serveControl(seen, 99|4, nil)(id, conn, r)
	})
	c.controlPort = port
	_, end, err := c.begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var release sync.Once
	defer release.Do(end)

	if err := c.EnqueueKey(t.Context(), queueIP1, "up"); err != nil {
		t.Fatal(err)
	}
	oldGeneration := generationOf(t, c, queueIP1)
	// Simulate a successful delete followed by a re-pair of the same IP: the
	// registry is published without the device and then with a fresh
	// generation.
	c.mu.Lock()
	device := c.devices[queueIP1]
	delete(c.devices, queueIP1)
	delete(c.generations, queueIP1)
	c.devices[queueIP1] = device
	c.generations[queueIP1] = c.newGenerationLocked()
	c.mu.Unlock()

	// A sentinel for another device proves the worker drained the stale action.
	if err := c.EnqueueKey(t.Context(), queueIP2, "down"); err != nil {
		t.Fatal(err)
	}
	release.Do(end)
	f := waitFrame(t, seen)
	if f.key != 20 {
		t.Fatalf("sentinel key = %d, want 20", f.key)
	}
	if got := conns.Load(); got != 1 {
		t.Fatalf("connections = %d, want 1 (the stale action must not connect)", got)
	}
	c.mu.Lock()
	stale := action{ip: queueIP1, generation: oldGeneration, expiresAt: time.Now().Add(time.Second)}
	c.mu.Unlock()
	if c.isCurrent(stale) {
		t.Fatal("action from before the delete is still current")
	}
	closeControl(t, c, queueIP2)
	h.close()
	if extra := drainControls(seen); len(extra) != 0 {
		t.Fatalf("unexpected frames: %v", extra)
	}
}

func TestEnqueueWriteTimeoutInvalidates(t *testing.T) {
	cfg := queueConfig()
	cfg.Write = 300 * time.Millisecond
	c, tv := queueClient(t, cfg, queueIP1, queueIP2)
	defer c.Close()
	releaseA := make(chan struct{})
	negotiated := make(chan struct{})
	var once sync.Once
	seen := make(chan controlFrame, 4)
	var conns atomic.Int32
	port, h := hub(t, tv, func(id int, conn *tls.Conn, r *bufio.Reader) error {
		conns.Add(1)
		if id == 0 {
			if err := negotiateControl(conn, r, 99|4); err != nil {
				return err
			}
			if err := startControl(conn); err != nil {
				return err
			}
			once.Do(func() { close(negotiated) })
			// Never read: the large frame below blocks until the write
			// deadline expires.
			<-releaseA
			return nil
		}
		return serveControl(seen, 99|4, nil)(id, conn, r)
	})
	t.Cleanup(func() { closeIfOpen(releaseA) })
	c.controlPort = port

	// Establish device 1's session first, then shrink its send buffer so the
	// large frame cannot be absorbed and the write deadline is reached.
	if err := c.Connect(t.Context(), queueIP1); err != nil {
		t.Fatal(err)
	}
	select {
	case <-negotiated:
	case <-time.After(2 * time.Second):
		t.Fatal("device 1 did not negotiate")
	}
	c.mu.Lock()
	s := c.controls[queueIP1]
	c.mu.Unlock()
	if s == nil {
		t.Fatal("device 1 session missing")
	}
	tcp, ok := s.NetConn().(*net.TCPConn)
	if !ok {
		t.Fatalf("control connection is %T, want *net.TCPConn", s.NetConn())
	}
	if err := tcp.SetWriteBuffer(1024); err != nil {
		t.Fatal(err)
	}

	large := strings.Repeat("a", 950*1024)
	if err := c.EnqueueText(t.Context(), queueIP1, large, false); err != nil {
		t.Fatalf("EnqueueText = %v", err)
	}
	gen := generationOf(t, c, queueIP1)
	if err := c.EnqueueKey(t.Context(), queueIP2, "home"); err != nil {
		t.Fatal(err)
	}
	select {
	case f := <-seen:
		t.Fatalf("device 2 ran while device 1's write was pending: %v", f)
	default:
	}
	f := waitFrame(t, seen)
	if f.key != 3 {
		t.Fatalf("device 2 key = %d, want 3", f.key)
	}
	if got := generationOf(t, c, queueIP1); got == gen {
		t.Fatal("write failure did not invalidate the generation")
	}
	if got := conns.Load(); got != 2 {
		t.Fatalf("connections = %d, want 2 (no retry)", got)
	}
	close(releaseA)
	closeControl(t, c, queueIP2)
	h.close()
}

func TestEnqueueTextAppendReplaceClear(t *testing.T) {
	c, tv := queueClient(t, queueConfig(), queueIP1)
	defer c.Close()
	seen := make(chan controlFrame, 8)
	port, h := hub(t, tv, serveControl(seen, 99|4, []*p.RemoteMessage{
		{RemoteImeKeyInject: &p.RemoteImeKeyInject{
			AppInfo:         &p.RemoteAppInfo{Counter: 5},
			TextFieldStatus: &p.RemoteTextFieldStatus{Value: "existing", Start: 8, End: 8, CounterField: 68},
		}},
	}))
	c.controlPort = port

	if err := c.EnqueueText(t.Context(), queueIP1, "hola", false); err != nil {
		t.Fatalf("append = %v", err)
	}
	f := waitFrame(t, seen)
	if f.edit == nil {
		t.Fatalf("append frame = %v, want a batch edit", f)
	}
	status := f.edit.GetEditInfo()[0].GetTextFieldStatus()
	if status.GetStart() != 4 || status.GetEnd() != 4 || status.GetValue() != "hola" {
		t.Fatalf("append status = %d/%d/%q, want 4/4/%q", status.GetStart(), status.GetEnd(), status.GetValue(), "hola")
	}

	if err := c.EnqueueText(t.Context(), queueIP1, "new", true); err != nil {
		t.Fatalf("replace = %v", err)
	}
	f = waitFrame(t, seen)
	status = f.edit.GetEditInfo()[0].GetTextFieldStatus()
	if status.GetStart() != 0 || status.GetEnd() != 8 || status.GetValue() != "new" {
		t.Fatalf("replace status = %d/%d/%q, want 0/8/%q", status.GetStart(), status.GetEnd(), status.GetValue(), "new")
	}

	if err := c.EnqueueText(t.Context(), queueIP1, "", true); err != nil {
		t.Fatalf("clear = %v", err)
	}
	f = waitFrame(t, seen)
	status = f.edit.GetEditInfo()[0].GetTextFieldStatus()
	if status.GetStart() != 0 || status.GetEnd() != 8 || status.GetValue() != "" {
		t.Fatalf("clear status = %d/%d/%q, want 0/8/%q", status.GetStart(), status.GetEnd(), status.GetValue(), "")
	}
	closeControl(t, c, queueIP1)
	h.close()
}

func TestEnqueueTextClearRequiresKnownField(t *testing.T) {
	tests := []struct {
		name     string
		offered  int32
		messages []*p.RemoteMessage
		connect  bool
	}{
		{name: "no session", offered: 99 | 4, connect: false},
		{name: "unknown field", offered: 99 | 4, connect: true},
		{name: "empty known field", offered: 99 | 4, connect: true, messages: []*p.RemoteMessage{
			{RemoteImeKeyInject: &p.RemoteImeKeyInject{TextFieldStatus: &p.RemoteTextFieldStatus{Value: "", Start: 0, End: 0, CounterField: 5}}},
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c, tv := queueClient(t, queueConfig(), queueIP1)
			defer c.Close()
			var conns atomic.Int32
			port, h := hub(t, tv, func(id int, conn *tls.Conn, r *bufio.Reader) error {
				conns.Add(1)
				return serveControl(make(chan controlFrame, 4), test.offered, test.messages)(id, conn, r)
			})
			c.controlPort = port
			if test.connect {
				if err := c.Connect(t.Context(), queueIP1); err != nil {
					t.Fatal(err)
				}
			}
			if err := c.EnqueueText(t.Context(), queueIP1, "", true); !errors.Is(err, ErrInvalidText) {
				t.Fatalf("clear = %v, want ErrInvalidText", err)
			}
			wantConns := int32(0)
			if test.connect {
				wantConns = 1
			}
			if got := conns.Load(); got != wantConns {
				t.Fatalf("connections = %d, want %d (the clear must not open a session)", got, wantConns)
			}
			if test.connect {
				closeControl(t, c, queueIP1)
			}
			h.close()
		})
	}
}

func TestEnqueueTextIMENotSupported(t *testing.T) {
	c, tv := queueClient(t, queueConfig(), queueIP1)
	defer c.Close()
	seen := make(chan controlFrame, 4)
	port, h := hub(t, tv, serveControl(seen, 99, nil))
	c.controlPort = port
	if err := c.Connect(t.Context(), queueIP1); err != nil {
		t.Fatal(err)
	}
	if err := c.EnqueueText(t.Context(), queueIP1, "hola", false); !errors.Is(err, ErrIMENotSupported) {
		t.Fatalf("append without IME = %v, want ErrIMENotSupported", err)
	}
	if err := c.EnqueueText(t.Context(), queueIP1, "new", true); !errors.Is(err, ErrIMENotSupported) {
		t.Fatalf("replace without IME = %v, want ErrIMENotSupported", err)
	}
	closeControl(t, c, queueIP1)
	h.close()
	if extra := drainControls(seen); len(extra) != 0 {
		t.Fatalf("unexpected frames: %v", extra)
	}
}

func TestEnqueueTextClearIMENotSupported(t *testing.T) {
	c, tv := queueClient(t, queueConfig(), queueIP1)
	defer c.Close()
	seen := make(chan controlFrame, 4)
	port, h := hub(t, tv, serveControl(seen, 99, []*p.RemoteMessage{
		{RemoteImeKeyInject: &p.RemoteImeKeyInject{
			TextFieldStatus: &p.RemoteTextFieldStatus{Value: "existing", Start: 8, End: 8, CounterField: 68},
		}},
	}))
	c.controlPort = port
	if err := c.Connect(t.Context(), queueIP1); err != nil {
		t.Fatal(err)
	}
	if err := c.EnqueueText(t.Context(), queueIP1, "", true); !errors.Is(err, ErrIMENotSupported) {
		t.Fatalf("clear without IME = %v, want ErrIMENotSupported", err)
	}
	closeControl(t, c, queueIP1)
	h.close()
	if extra := drainControls(seen); len(extra) != 0 {
		t.Fatalf("unexpected frames: %v", extra)
	}
}

func TestEnqueueTextAdmissionPrecedence(t *testing.T) {
	t.Run("closed", func(t *testing.T) {
		c, tv := queueClient(t, queueConfig(), queueIP1)
		seen := make(chan controlFrame, 4)
		port, h := hub(t, tv, serveControl(seen, 99, nil))
		c.controlPort = port
		if err := c.Connect(t.Context(), queueIP1); err != nil {
			t.Fatal(err)
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		if err := c.EnqueueText(t.Context(), queueIP1, "hola", false); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("closed text = %v, want ErrUnavailable", err)
		}
		h.close()
	})
	t.Run("pairing", func(t *testing.T) {
		c, tv := queueClient(t, queueConfig(), queueIP1)
		defer c.Close()
		seen := make(chan controlFrame, 4)
		port, h := hub(t, tv, serveControl(seen, 99, nil))
		c.controlPort = port
		if err := c.Connect(t.Context(), queueIP1); err != nil {
			t.Fatal(err)
		}
		c.mu.Lock()
		c.pair = &pairingSession{ip: queueIP1}
		c.mu.Unlock()
		if err := c.EnqueueText(t.Context(), queueIP1, "hola", false); !errors.Is(err, ErrPairingInProgress) {
			t.Fatalf("pairing text = %v, want ErrPairingInProgress", err)
		}
		closeControl(t, c, queueIP1)
		h.close()
	})
	t.Run("unknown device", func(t *testing.T) {
		c, _ := queueClient(t, queueConfig())
		defer c.Close()
		if err := c.EnqueueText(t.Context(), queueIP1, "hola", false); !errors.Is(err, ErrDeviceNotFound) {
			t.Fatalf("unknown device = %v, want ErrDeviceNotFound", err)
		}
	})
}

func TestEnqueueTextWithoutSessionAdmitted(t *testing.T) {
	c, tv := queueClient(t, queueConfig(), queueIP1)
	defer c.Close()
	seen := make(chan controlFrame, 4)
	port, h := hub(t, tv, serveControl(seen, 99|4, nil))
	c.controlPort = port
	if err := c.EnqueueText(t.Context(), queueIP1, "hola", false); err != nil {
		t.Fatalf("admission without a session = %v", err)
	}
	f := waitFrame(t, seen)
	if f.edit == nil || f.edit.GetEditInfo()[0].GetTextFieldStatus().GetValue() != "hola" {
		t.Fatalf("frame = %v, want an append of hola", f)
	}
	closeControl(t, c, queueIP1)
	h.close()
}

func TestEnqueueTextThenKeyOrder(t *testing.T) {
	c, tv := queueClient(t, queueConfig(), queueIP1)
	defer c.Close()
	seen := make(chan controlFrame, 4)
	port, h := hub(t, tv, serveControl(seen, 99|4, nil))
	c.controlPort = port
	if err := c.EnqueueText(t.Context(), queueIP1, "hola", false); err != nil {
		t.Fatal(err)
	}
	if err := c.EnqueueKey(t.Context(), queueIP1, "enter"); err != nil {
		t.Fatal(err)
	}
	first := waitFrame(t, seen)
	if first.edit == nil {
		t.Fatalf("first frame = %v, want text", first)
	}
	second := waitFrame(t, seen)
	if second.key != 66 {
		t.Fatalf("second frame key = %d, want 66", second.key)
	}
	closeControl(t, c, queueIP1)
	h.close()
}

func TestEnqueueAdmissionErrors(t *testing.T) {
	c, _ := queueClient(t, queueConfig(), queueIP1)
	defer c.Close()
	if err := c.EnqueueKey(t.Context(), netip.MustParseAddr("8.8.8.8"), "up"); !errors.Is(err, ErrInvalidIP) {
		t.Fatalf("public IP = %v, want ErrInvalidIP", err)
	}
	if err := c.EnqueueKey(t.Context(), queueIP1, "nope"); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("unknown key = %v, want ErrInvalidKey", err)
	}
	if err := c.EnqueueKey(t.Context(), queueIP2, "up"); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("unknown device = %v, want ErrDeviceNotFound", err)
	}
	if err := c.EnqueueText(t.Context(), netip.MustParseAddr("8.8.8.8"), "x", false); !errors.Is(err, ErrInvalidIP) {
		t.Fatalf("public IP text = %v, want ErrInvalidIP", err)
	}
	if err := c.EnqueueText(t.Context(), queueIP1, "", false); !errors.Is(err, ErrInvalidText) {
		t.Fatalf("empty append = %v, want ErrInvalidText", err)
	}
	if err := c.EnqueueText(t.Context(), queueIP1, "   ", true); !errors.Is(err, ErrInvalidText) {
		t.Fatalf("blank replace = %v, want ErrInvalidText", err)
	}
	if err := c.EnqueueText(t.Context(), queueIP1, "", true); !errors.Is(err, ErrInvalidText) {
		t.Fatalf("clear without a session = %v, want ErrInvalidText", err)
	}
}

func TestReadyControlLocked(t *testing.T) {
	c, _ := queueClient(t, queueConfig(), queueIP1)
	defer c.Close()
	readyOnly := &controlSession{ready: make(chan struct{}), done: make(chan struct{})}
	close(readyOnly.ready)
	both := &controlSession{ready: make(chan struct{}), done: make(chan struct{})}
	close(both.ready)
	close(both.done)
	connecting := &controlSession{ready: make(chan struct{}), done: make(chan struct{})}

	tests := []struct {
		name    string
		session *controlSession
		want    bool
	}{
		{"ready and closed", both, false},
		{"ready", readyOnly, true},
		{"connecting", connecting, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c.mu.Lock()
			previous := c.controls[queueIP1]
			c.controls[queueIP1] = test.session
			_, _, ok := c.readyControlLocked(queueIP1)
			if previous == nil {
				delete(c.controls, queueIP1)
			} else {
				c.controls[queueIP1] = previous
			}
			c.mu.Unlock()
			if ok != test.want {
				t.Fatalf("readyControlLocked = %t, want %t", ok, test.want)
			}
		})
	}
}

func TestEnqueueContextCanceled(t *testing.T) {
	c, tv := queueClient(t, queueConfig(), queueIP1)
	defer c.Close()
	seen := make(chan controlFrame, 4)
	port, h := hub(t, tv, serveControl(seen, 99|4, nil))
	c.controlPort = port

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.EnqueueKey(canceled, queueIP1, "up"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request = %v, want context.Canceled", err)
	}
	if got := len(c.actions); got != 0 {
		t.Fatalf("canceled request admitted %d actions", got)
	}

	// A request canceled after admission must not cancel the action: the
	// worker runs under the client context.
	ctx, cancel2 := context.WithCancel(t.Context())
	if err := c.EnqueueKey(ctx, queueIP1, "up"); err != nil {
		t.Fatal(err)
	}
	cancel2()
	f := waitFrame(t, seen)
	if f.key != 19 {
		t.Fatalf("key = %d, want 19", f.key)
	}
	closeControl(t, c, queueIP1)
	h.close()
}

func TestSetAliasKeepsGeneration(t *testing.T) {
	c, tv := queueClient(t, queueConfig(), queueIP1)
	defer c.Close()
	seen := make(chan controlFrame, 4)
	port, h := hub(t, tv, serveControl(seen, 99|4, nil))
	c.controlPort = port
	gen := generationOf(t, c, queueIP1)
	if err := c.SetAlias(t.Context(), queueIP1, "Living room"); err != nil {
		t.Fatal(err)
	}
	if got := generationOf(t, c, queueIP1); got != gen {
		t.Fatalf("SetAlias changed the generation: %d -> %d", gen, got)
	}
	if err := c.EnqueueKey(t.Context(), queueIP1, "up"); err != nil {
		t.Fatal(err)
	}
	f := waitFrame(t, seen)
	if f.key != 19 {
		t.Fatalf("key = %d, want 19", f.key)
	}
	closeControl(t, c, queueIP1)
	h.close()
}

func TestDeleteStorageFailure(t *testing.T) {
	dir := t.TempDir()
	c, _ := queueClientDir(t, queueConfig(), dir, queueIP1)
	defer c.Close()
	// A directory where devices.json should be makes the atomic rename fail.
	if err := os.Remove(filepath.Join(dir, storage.RegistryFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, storage.RegistryFile), 0o755); err != nil {
		t.Fatal(err)
	}
	gen := generationOf(t, c, queueIP1)
	if err := c.DeleteDevice(t.Context(), queueIP1); !errors.Is(err, ErrStorage) {
		t.Fatalf("DeleteDevice = %v, want ErrStorage", err)
	}
	if devices := c.Devices(); len(devices) != 1 || devices[0].IP != queueIP1 {
		t.Fatalf("registry changed after a failed delete: %v", devices)
	}
	if got := generationOf(t, c, queueIP1); got != gen {
		t.Fatalf("failed delete changed the generation: %d -> %d", gen, got)
	}
}

func TestGenerationLifecycle(t *testing.T) {
	c, tv := queueClient(t, queueConfig(), queueIP1)
	defer c.Close()
	seen := make(chan controlFrame, 4)
	port, h := hub(t, tv, serveControl(seen, 99|4, nil))

	gen0 := generationOf(t, c, queueIP1)
	secret, code := pairingSecretFor(t, c, tv)
	c.pairingPort = pairingServer(t, tv, secret)
	info, err := c.StartPairing(t.Context(), queueIP1, nil)
	if err != nil {
		t.Fatal(err)
	}
	gen1 := generationOf(t, c, queueIP1)
	if gen1 == gen0 {
		t.Fatal("StartPairing did not bump the generation")
	}
	if err := c.ConfirmPairing(t.Context(), info.ID, code); err != nil {
		t.Fatal(err)
	}
	gen2 := generationOf(t, c, queueIP1)
	if gen2 == gen1 {
		t.Fatal("ConfirmPairing did not bump the generation")
	}
	c.mu.Lock()
	stale := action{ip: queueIP1, generation: gen0, expiresAt: time.Now().Add(time.Second)}
	c.mu.Unlock()
	if c.isCurrent(stale) {
		t.Fatal("action from before pairing is still current")
	}
	if err := c.DeleteDevice(t.Context(), queueIP1); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	_, kept := c.generations[queueIP1]
	c.mu.Unlock()
	if kept {
		t.Fatal("DeleteDevice kept the generation")
	}

	// Re-pair the same IP and check that a fresh action executes.
	secret, code = pairingSecretFor(t, c, tv)
	c.pairingPort = pairingServer(t, tv, secret)
	info, err = c.StartPairing(t.Context(), queueIP1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.ConfirmPairing(t.Context(), info.ID, code); err != nil {
		t.Fatal(err)
	}
	c.controlPort = port
	if err := c.EnqueueKey(t.Context(), queueIP1, "up"); err != nil {
		t.Fatal(err)
	}
	f := waitFrame(t, seen)
	if f.key != 19 {
		t.Fatalf("key after re-pair = %d, want 19", f.key)
	}
	closeControl(t, c, queueIP1)
	h.close()
}

func TestCloseQueueShutdown(t *testing.T) {
	c, tv := queueClient(t, queueConfig(), queueIP1)
	seen := make(chan controlFrame, 4)
	port, _ := hub(t, tv, serveControl(seen, 99|4, nil))
	c.controlPort = port
	before := runtime.NumGoroutine()

	_, end, err := c.begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var release sync.Once
	defer release.Do(end)
	if err := c.EnqueueKey(t.Context(), queueIP1, "up"); err != nil {
		t.Fatal(err)
	}
	if err := c.EnqueueKey(t.Context(), queueIP1, "down"); err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() { closed <- c.Close() }()
	select {
	case err := <-closed:
		t.Fatalf("Close returned while the gate was held: %v", err)
	default:
	}
	// Wait until Close has marked the client closed and canceled its context
	// before releasing the gate, so the worker drops the pending actions
	// instead of starting them.
	canceled := make(chan struct{})
	go func() { <-c.ctx.Done(); close(canceled) }()
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not cancel the client context")
	}
	release.Do(end)
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not finish")
	}
	// Pending actions are dropped, not executed: no session is opened and no
	// frame is written.
	if _, connected := func() (netip.Addr, bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, ok := c.controls[queueIP1]
		return queueIP1, ok
	}(); connected {
		t.Fatal("shutdown opened a control session")
	}
	if extra := drainControls(seen); len(extra) != 0 {
		t.Fatalf("shutdown executed pending actions: %v", extra)
	}
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("goroutines before = %d, after = %d", before, after)
	}
}

func TestCloseDuringWrite(t *testing.T) {
	cfg := queueConfig()
	cfg.Write = time.Second
	c, tv := queueClient(t, cfg, queueIP1)
	defer c.Close()
	release := make(chan struct{})
	negotiated := make(chan struct{})
	writing := make(chan struct{})
	var once, writingOnce sync.Once
	port, _ := hub(t, tv, func(id int, conn *tls.Conn, r *bufio.Reader) error {
		if err := negotiateControl(conn, r, 99|4); err != nil {
			return err
		}
		if err := startControl(conn); err != nil {
			return err
		}
		once.Do(func() { close(negotiated) })
		// Read one byte so the test knows the large frame is on the wire and
		// the worker is blocked writing the rest.
		if _, err := r.ReadByte(); err != nil {
			return err
		}
		writingOnce.Do(func() { close(writing) })
		<-release
		return nil
	})
	t.Cleanup(func() { closeIfOpen(release) })
	c.controlPort = port
	if err := c.Connect(t.Context(), queueIP1); err != nil {
		t.Fatal(err)
	}
	select {
	case <-negotiated:
	case <-time.After(2 * time.Second):
		t.Fatal("device 1 did not negotiate")
	}
	c.mu.Lock()
	s := c.controls[queueIP1]
	c.mu.Unlock()
	if s == nil {
		t.Fatal("device 1 session missing")
	}
	tcp, ok := s.NetConn().(*net.TCPConn)
	if !ok {
		t.Fatalf("control connection is %T, want *net.TCPConn", s.NetConn())
	}
	if err := tcp.SetWriteBuffer(1024); err != nil {
		t.Fatal(err)
	}
	before := runtime.NumGoroutine()
	if err := c.EnqueueText(t.Context(), queueIP1, strings.Repeat("a", 950*1024), false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-writing:
	case <-time.After(2 * time.Second):
		t.Fatal("the large frame never reached the wire")
	}
	closed := make(chan error, 1)
	go func() { closed <- c.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Close did not finish during an in-flight write")
	}
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("goroutines before = %d, after = %d", before, after)
	}
}

func TestEnqueueConcurrentClose(t *testing.T) {
	c, _ := queueClient(t, queueConfig(), queueIP1)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				if err := c.EnqueueKey(t.Context(), queueIP1, "up"); err != nil {
					return
				}
			}
		})
	}
	for range 4 {
		wg.Go(func() { _ = c.Close() })
	}
	wg.Wait()
	if err := c.EnqueueKey(t.Context(), queueIP1, "up"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("EnqueueKey after Close = %v, want ErrUnavailable", err)
	}
}
