package remote

import (
	"net/netip"
	"time"
)

// actionKind identifies the operation carried by an action.
type actionKind uint8

const (
	keyAction actionKind = iota + 1
	textAction
)

// action is one queued control operation. It is immutable after creation:
// the queue and its worker never modify its fields.
type action struct {
	kind       actionKind
	ip         netip.Addr
	key        Key
	text       string
	replace    bool
	generation uint64
	expiresAt  time.Time
}
