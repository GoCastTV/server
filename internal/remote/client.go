package remote

import (
	"bufio"
	"context"
	"crypto/rsa"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/GoCastTV/server/internal/identity"
	"github.com/GoCastTV/server/internal/storage"
)

type Config struct {
	Pairing, Connect, Handshake, Protocol, Write, Idle time.Duration
	QueueCapacity                                      int           // 0 means the default of 64.
	ActionTTL                                          time.Duration // 0 means the default of 3s.
}

const (
	defaultQueueCapacity = 64
	minQueueCapacity     = 1
	maxQueueCapacity     = 1024
	defaultActionTTL     = 3 * time.Second
	minActionTTL         = 100 * time.Millisecond
	maxActionTTL         = 30 * time.Second
)

// normalizeConfig applies the queue defaults and rejects explicit values
// outside the supported ranges. A zero value always selects the default.
func normalizeConfig(cfg Config) (Config, error) {
	if cfg.QueueCapacity == 0 {
		cfg.QueueCapacity = defaultQueueCapacity
	} else if cfg.QueueCapacity < minQueueCapacity || cfg.QueueCapacity > maxQueueCapacity {
		return Config{}, fmt.Errorf("queue capacity %d must be between %d and %d", cfg.QueueCapacity, minQueueCapacity, maxQueueCapacity)
	}
	if cfg.ActionTTL == 0 {
		cfg.ActionTTL = defaultActionTTL
	} else if cfg.ActionTTL < minActionTTL || cfg.ActionTTL > maxActionTTL {
		return Config{}, fmt.Errorf("action TTL %s must be between %s and %s", cfg.ActionTTL, minActionTTL, maxActionTTL)
	}
	return cfg, nil
}

type Client struct {
	cfg                      Config
	identity                 *identity.Identity
	dir, clientPin           string
	devices                  map[netip.Addr]storage.Device
	pair                     *pairingSession
	expired                  string
	controls                 map[netip.Addr]*controlSession
	rejected                 map[netip.Addr]bool
	ctx                      context.Context
	cancel                   context.CancelFunc
	operation                sync.Mutex
	mu                       sync.Mutex
	workers                  sync.WaitGroup
	pairingPort, controlPort uint16
	testDialIP               netip.Addr
}

type connection struct {
	*tls.Conn
	reader *bufio.Reader
}

func New(dir string, cfg Config) (*Client, error) {
	cfg, err := normalizeConfig(cfg)
	if err != nil {
		return nil, err
	}
	id, err := identity.Load(dir)
	if err != nil {
		return nil, err
	}
	pin := storage.Pin(id.Certificate.RawSubjectPublicKeyInfo)
	d, err := storage.Load(dir, pin)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Client{cfg: cfg, identity: id, dir: dir, clientPin: pin, devices: d, controls: make(map[netip.Addr]*controlSession), rejected: make(map[netip.Addr]bool), ctx: ctx, cancel: cancel, pairingPort: 6467, controlPort: 6466}, nil
}

func (c *Client) begin(ctx context.Context) (context.Context, func(), error) {
	if !c.operation.TryLock() {
		c.mu.Lock()
		pairing := c.pair != nil
		c.mu.Unlock()
		if pairing {
			return nil, nil, ErrPairingInProgress
		}
		return nil, nil, ErrBusy
	}
	if c.ctx.Err() != nil {
		c.operation.Unlock()
		return nil, nil, ErrUnavailable
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.ctx, cancel)
	return ctx, func() { stop(); cancel(); c.operation.Unlock() }, nil
}

func (c *Client) dial(ctx context.Context, ip netip.Addr, port uint16, pin string) (*connection, error) {
	if c.testDialIP.IsValid() {
		ip = c.testDialIP
	}
	addr := net.JoinHostPort(ip.String(), strconv.Itoa(int(port)))
	dialer := net.Dialer{Timeout: c.cfg.Connect}
	raw, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, classify(err)
	}
	conn := tls.Client(raw, &tls.Config{
		MinVersion:         tls.VersionTLS12,
		Certificates:       []tls.Certificate{c.identity.TLSCertificate},
		InsecureSkipVerify: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 {
				return ErrProtocol
			}
			leaf := state.PeerCertificates[0]
			if pin != "" && storage.Pin(leaf.RawSubjectPublicKeyInfo) != pin {
				return ErrIdentityChanged
			}
			if _, ok := leaf.PublicKey.(*rsa.PublicKey); !ok {
				return fmt.Errorf("%w: expected RSA leaf", ErrProtocol)
			}
			return nil
		},
	})
	handshake, cancel := context.WithTimeout(ctx, c.cfg.Handshake)
	defer cancel()
	if err := conn.HandshakeContext(handshake); err != nil {
		raw.Close()
		return nil, classify(err)
	}
	return &connection{conn, bufio.NewReader(conn)}, nil
}

func (c *Client) Close() error {
	c.cancel()
	c.operation.Lock()
	defer c.operation.Unlock()
	c.mu.Lock()
	if c.pair != nil {
		c.finishPairLocked(c.pair)
	}
	for _, control := range c.controls {
		control.NetConn().Close()
	}
	c.mu.Unlock()
	c.workers.Wait()
	return nil
}

func (c *Client) report(stage string, ip netip.Addr, err error) {
	slog.Debug("remote operation failed", "stage", stage, "device", ip, "error_type", fmt.Sprintf("%T", err))
}

func (c *connection) bind(ctx context.Context, deadline time.Time) func() {
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	c.SetDeadline(deadline)
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { c.SetDeadline(time.Now()); close(done) })
	return func() {
		if !stop() {
			<-done
		}
		c.SetDeadline(time.Time{})
	}
}
