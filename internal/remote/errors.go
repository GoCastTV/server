package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
)

var (
	ErrInvalidAlias      = errors.New("invalid device alias")
	ErrDeviceNotFound    = errors.New("device not found")
	ErrPairingRequired   = errors.New("pairing required")
	ErrPairingInProgress = errors.New("pairing in progress")
	ErrBusy              = errors.New("operation in progress")
	ErrSessionNotFound   = errors.New("pairing session not found")
	ErrSessionExpired    = errors.New("pairing session expired")
	ErrInvalidCode       = errors.New("invalid pairing code")
	ErrProtocol          = errors.New("protocol error")
	ErrIdentityChanged   = errors.New("device identity changed")
	ErrUnavailable       = errors.New("device unavailable")
	ErrTimeout           = errors.New("device timeout")
	ErrStorage           = errors.New("storage error")
	ErrInvalidIP         = errors.New("invalid device IP")
	ErrInvalidKey        = errors.New("invalid key")
	ErrInvalidText       = errors.New("invalid text")
	ErrIMENotSupported   = errors.New("IME not supported")
	ErrQueueFull         = errors.New("action queue full")
)

func classify(err error) error {
	if err == nil {
		return nil
	}
	if strings.HasSuffix(err.Error(), "remote error: tls: unknown certificate") {
		return fmt.Errorf("%w: %w", ErrPairingRequired, err)
	}
	if e, ok := errors.AsType[net.Error](err); ok && e.Timeout() || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", ErrTimeout, err)
	}
	if errors.Is(err, ErrIdentityChanged) || errors.Is(err, ErrProtocol) {
		return err
	}
	if _, ok := errors.AsType[*net.OpError](err); ok || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, context.Canceled) {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return fmt.Errorf("%w: %w", ErrProtocol, err)
}
