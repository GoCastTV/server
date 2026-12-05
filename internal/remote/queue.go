package remote

import (
	"context"
	"log/slog"
	"net/netip"
	"time"
)

// EnqueueKey admits a key action for asynchronous execution. Syntactic
// validation happens before the admission lock; the admission itself performs
// no I/O and never waits for the operation gate. The returned error reports
// whether the action was admitted, not whether it ran.
func (c *Client) EnqueueKey(ctx context.Context, ip netip.Addr, key Key) error {
	if !ip.Is4() || !ip.IsPrivate() {
		return ErrInvalidIP
	}
	if _, ok := keyCodes[key]; !ok {
		return ErrInvalidKey
	}
	return c.enqueue(ctx, action{
		kind:      keyAction,
		ip:        ip,
		key:       key,
		expiresAt: time.Now().Add(c.cfg.ActionTTL),
	})
}

// EnqueueText admits a text action for asynchronous execution. An append is
// validated with validateText and a replacement with validateReplace. Clearing
// (replace with empty text) requires a ready control session with a known
// non-empty field at admission time; otherwise it is rejected with
// ErrInvalidText instead of being admitted to fail later.
func (c *Client) EnqueueText(ctx context.Context, ip netip.Addr, text string, replace bool) error {
	if !ip.Is4() || !ip.IsPrivate() {
		return ErrInvalidIP
	}
	if replace {
		if err := validateReplace(text); err != nil {
			return err
		}
	} else {
		if err := validateText(text); err != nil {
			return err
		}
	}
	if replace && text == "" {
		return c.enqueueClear(ctx, ip)
	}
	return c.enqueueText(ctx, action{
		kind:      textAction,
		ip:        ip,
		text:      text,
		replace:   replace,
		expiresAt: time.Now().Add(c.cfg.ActionTTL),
	})
}

// enqueueText admits a non-clear text action. The IME check happens under the
// same critical section as the rest of admission, so closed, context, device,
// pairing and rejection errors take precedence over ErrIMENotSupported.
func (c *Client) enqueueText(ctx context.Context, a action) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	generation, err := c.admitTextLocked(ctx, a.ip)
	if err != nil {
		return err
	}
	a.generation = generation
	return c.offerLocked(a)
}

// enqueue validates admission and offers the action without blocking. The
// channel send happens under mu so a concurrent Close cannot observe an
// admission that started before shutdown and still report success.
func (c *Client) enqueue(ctx context.Context, a action) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	generation, err := c.admitLocked(ctx, a.ip)
	if err != nil {
		return err
	}
	a.generation = generation
	return c.offerLocked(a)
}

// enqueueClear admits a field clear. The field is read in two phases: the
// session and its generation are captured under mu, the field is read under
// imeMu, then mu is reacquired and the whole admission is revalidated before
// the action is offered. A state change in between rejects the clear.
func (c *Client) enqueueClear(ctx context.Context, ip netip.Addr) error {
	c.mu.Lock()
	if _, err := c.admitLocked(ctx, ip); err != nil {
		c.mu.Unlock()
		return err
	}
	s, generation, ok := c.readyControlLocked(ip)
	if !ok {
		c.mu.Unlock()
		return ErrInvalidText
	}
	if !s.supportsIME() {
		c.mu.Unlock()
		return ErrIMENotSupported
	}
	c.mu.Unlock()
	s.imeMu.Lock()
	known, value := s.fieldKnown, s.fieldValue
	s.imeMu.Unlock()
	if !known || value == "" {
		return ErrInvalidText
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := c.admitLocked(ctx, ip); err != nil {
		return err
	}
	if c.controls[ip] != s || c.generations[ip] != generation {
		return ErrInvalidText
	}
	if !s.supportsIME() {
		return ErrIMENotSupported
	}
	return c.offerLocked(action{
		kind:       textAction,
		ip:         ip,
		replace:    true,
		generation: generation,
		expiresAt:  time.Now().Add(c.cfg.ActionTTL),
	})
}

// admitLocked reports whether an action for ip may be admitted. The caller
// must hold mu. It performs no I/O and does not wait for the gate.
func (c *Client) admitLocked(ctx context.Context, ip netip.Addr) (uint64, error) {
	if c.closed {
		return 0, ErrUnavailable
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if _, ok := c.devices[ip]; !ok {
		return 0, ErrDeviceNotFound
	}
	if c.pair != nil && c.pair.ip == ip {
		return 0, ErrPairingInProgress
	}
	if c.rejected[ip] {
		return 0, ErrPairingRequired
	}
	return c.generations[ip], nil
}

// admitTextLocked validates a text action and then applies the best-effort IME
// check. The caller must hold mu. A ready session without IME is rejected at
// admission; without a ready session the action is admitted and may fail at
// execution time.
func (c *Client) admitTextLocked(ctx context.Context, ip netip.Addr) (uint64, error) {
	generation, err := c.admitLocked(ctx, ip)
	if err != nil {
		return 0, err
	}
	if s, _, ok := c.readyControlLocked(ip); ok && !s.supportsIME() {
		return 0, ErrIMENotSupported
	}
	return generation, nil
}

// offerLocked performs the non-blocking channel send. The caller must hold mu.
func (c *Client) offerLocked(a action) error {
	select {
	case c.actions <- a:
		return nil
	default:
		return ErrQueueFull
	}
}

// readyControlLocked returns the ready control session for ip and its
// generation. The caller must hold mu.
func (c *Client) readyControlLocked(ip netip.Addr) (*controlSession, uint64, bool) {
	s := c.controls[ip]
	if s == nil {
		return nil, 0, false
	}
	// A session that reached ready and later closed has both channels closed;
	// check done first so it is never reported as ready.
	select {
	case <-s.done:
		return nil, 0, false
	default:
	}
	select {
	case <-s.ready:
	default:
		return nil, 0, false
	}
	return s, c.generations[ip], true
}

// processActions is the single queue worker. It runs until the client context
// is canceled and never drains pending actions on shutdown.
func (c *Client) processActions() {
	defer c.queueWG.Done()
	for {
		// Prefer shutdown over draining: once the client context is done the
		// remaining actions are dropped, not executed.
		select {
		case <-c.ctx.Done():
			return
		default:
		}
		select {
		case <-c.ctx.Done():
			return
		case a := <-c.actions:
			if c.ctx.Err() != nil {
				return
			}
			c.executeQueued(a)
		}
	}
}

// executeQueued runs one admitted action under its absolute deadline. It never
// retries: a failure or an expiry invalidates the generation so later actions
// admitted against the same session state are dropped.
func (c *Client) executeQueued(a action) {
	if !time.Now().Before(a.expiresAt) {
		c.expireAction(a)
		return
	}
	if !c.isCurrent(a) {
		return
	}
	ctx, cancel := context.WithDeadline(c.ctx, a.expiresAt)
	defer cancel()
	execCtx, end, err := c.beginQueued(ctx)
	if err != nil {
		c.failAction(a, err)
		return
	}
	defer end()
	if !time.Now().Before(a.expiresAt) {
		c.expireAction(a)
		return
	}
	if !c.isCurrent(a) {
		return
	}
	var execErr error
	switch a.kind {
	case keyAction:
		execErr = c.sendKeyLocked(execCtx, a.ip, a.key)
	case textAction:
		if a.replace {
			execErr = c.replaceTextLocked(execCtx, a.ip, a.text)
		} else {
			execErr = c.sendTextLocked(execCtx, a.ip, a.text)
		}
	default:
		return
	}
	if execErr != nil {
		c.failAction(a, execErr)
	}
}

// isCurrent reports whether a is still admissible: the client is open, the
// device exists, its generation is unchanged, and no pairing or rejection
// blocks it. The caller must not hold mu.
func (c *Client) isCurrent(a action) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	if _, ok := c.devices[a.ip]; !ok {
		return false
	}
	if c.generations[a.ip] != a.generation {
		return false
	}
	if c.pair != nil && c.pair.ip == a.ip {
		return false
	}
	if c.rejected[a.ip] {
		return false
	}
	return true
}

// invalidateIfCurrent moves the device to a fresh generation, but only when
// the action still belongs to the current one. It never touches other devices.
func (c *Client) invalidateIfCurrent(a action) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	if _, ok := c.devices[a.ip]; !ok {
		return
	}
	if c.generations[a.ip] != a.generation {
		return
	}
	c.generations[a.ip] = c.newGenerationLocked()
}

// newGenerationLocked returns the next monotonic generation. The caller must
// hold mu. Generations start at 1 and are never reused.
func (c *Client) newGenerationLocked() uint64 {
	c.nextGeneration++
	return c.nextGeneration
}

func (c *Client) failAction(a action, err error) {
	c.invalidateIfCurrent(a)
	c.report("action", a.ip, err)
}

func (c *Client) expireAction(a action) {
	c.invalidateIfCurrent(a)
	slog.Debug("remote action expired", "device", a.ip, "kind", a.kind)
}
