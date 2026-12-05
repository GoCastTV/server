package remote

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/GoCastTV/server/internal/identity"
)

// newGateClient returns a client with an identity and no devices, suitable for
// gate lifecycle tests. Close is idempotent, so cleanup is safe.
func newGateClient(t *testing.T) *Client {
	t.Helper()
	dir := t.TempDir()
	if _, _, err := identity.Ensure(dir); err != nil {
		t.Fatal(err)
	}
	c, err := New(dir, Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestBeginBusyWhileGateHeld(t *testing.T) {
	c := newGateClient(t)
	_, end, err := c.begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var release sync.Once
	defer release.Do(end)
	// The gate is held, so a second administrative begin must fail without
	// blocking. Calling it synchronously proves it does not wait.
	if _, _, err := c.begin(t.Context()); !errors.Is(err, ErrBusy) {
		t.Fatalf("begin while gate held = %v, want ErrBusy", err)
	}
	release.Do(end)
	// With the gate free, a queued acquisition succeeds immediately.
	if _, qend, err := c.beginQueued(t.Context()); err != nil {
		t.Fatalf("beginQueued with a free gate = %v, want success", err)
	} else {
		qend()
	}
}

func TestBeginPairingInProgressWhileGateHeld(t *testing.T) {
	c := newGateClient(t)
	_, end, err := c.begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	c.mu.Lock()
	c.pair = &pairingSession{}
	c.mu.Unlock()
	if _, _, err := c.begin(t.Context()); !errors.Is(err, ErrPairingInProgress) {
		t.Fatalf("begin during pairing = %v, want ErrPairingInProgress", err)
	}
	c.mu.Lock()
	c.pair = nil
	c.mu.Unlock()
}

func TestBeginQueuedWaitsForGate(t *testing.T) {
	c := newGateClient(t)
	_, end, err := c.begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var release sync.Once
	defer release.Do(end)
	type result struct {
		end func()
		err error
	}
	done := make(chan result, 1)
	go func() {
		_, qend, qerr := c.beginQueued(t.Context())
		done <- result{end: qend, err: qerr}
	}()
	// The gate is held, so the queued call cannot have finished successfully.
	select {
	case r := <-done:
		t.Fatalf("beginQueued returned while the gate was held: %v", r.err)
	default:
	}
	release.Do(end)
	r := <-done
	if r.err != nil {
		t.Fatalf("beginQueued while waiting = %v, want success", r.err)
	}
	r.end()
	// The released token must be available again.
	_, end2, err := c.begin(t.Context())
	if err != nil {
		t.Fatalf("begin after queued release = %v, want success", err)
	}
	end2()
}

func TestBeginQueuedDeadline(t *testing.T) {
	c := newGateClient(t)
	_, end, err := c.begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, _, err := c.beginQueued(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("beginQueued with deadline = %v, want %v", err, context.DeadlineExceeded)
	}
	// The timed-out call must not have consumed the held token.
	if _, _, err := c.begin(t.Context()); !errors.Is(err, ErrBusy) {
		t.Fatalf("begin after deadline = %v, want ErrBusy", err)
	}
}

func TestBeginQueuedClientCancel(t *testing.T) {
	c := newGateClient(t)
	_, end, err := c.begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var release sync.Once
	defer release.Do(end)
	done := make(chan error, 1)
	go func() {
		_, _, err := c.beginQueued(t.Context())
		done <- err
	}()
	c.cancel()
	select {
	case err := <-done:
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("beginQueued after client cancel = %v, want ErrUnavailable", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("beginQueued did not observe client cancellation")
	}
	// A closed client reports ErrUnavailable even while the gate is held.
	if _, _, err := c.begin(t.Context()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("begin after client cancel = %v, want ErrUnavailable", err)
	}
	release.Do(end)
}

func TestCloseIdempotentConcurrent(t *testing.T) {
	c := newGateClient(t)
	before := runtime.NumGoroutine()
	const callers = 8
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for range callers {
		wg.Go(func() { errs <- c.Close() })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("Close = %v, want nil", err)
		}
	}
	if err := c.Close(); err != nil {
		t.Fatalf("repeated Close = %v, want nil", err)
	}
	// The closed client reports ErrUnavailable, and Close restored the gate
	// token exactly once.
	if _, _, err := c.begin(t.Context()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("begin after Close = %v, want ErrUnavailable", err)
	}
	if got := len(c.gate); got != 1 {
		t.Fatalf("gate tokens after Close = %d, want 1", got)
	}
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("goroutines before Close = %d, after = %d, want no leak", before, after)
	}
}

func TestCloseWithContextRespectingHolder(t *testing.T) {
	c := newGateClient(t)
	acquired := make(chan struct{})
	holderDone := make(chan struct{})
	go func() {
		defer close(holderDone)
		_, end, err := c.begin(t.Context())
		if err != nil {
			return
		}
		close(acquired)
		// An administrative operation blocked on I/O honors c.ctx.
		<-c.ctx.Done()
		end()
	}()
	<-acquired
	closed := make(chan error, 1)
	go func() { closed <- c.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close = %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close deadlocked while the gate was held")
	}
	<-holderDone
	if got := len(c.gate); got != 1 {
		t.Fatalf("gate tokens after Close = %d, want 1", got)
	}
}

func TestCloseClosesControlSessions(t *testing.T) {
	c, ip, tv := textClient(t)
	closedByClient := make(chan struct{})
	c.controlPort = imeControl(t, tv, 99|4, nil, func(_ *tls.Conn, r *bufio.Reader) error {
		if _, err := r.ReadByte(); !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
			return fmt.Errorf("expected control socket closure, got %v", err)
		}
		close(closedByClient)
		return nil
	})
	if err := c.Connect(t.Context(), ip); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-closedByClient:
	case <-time.After(2 * time.Second):
		t.Fatal("control session was left open after Close")
	}
}
