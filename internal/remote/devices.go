package remote

import (
	"context"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/GoCastTV/server/internal/storage"
)

type DeviceStatus struct {
	Alias    string      `json:"alias"`
	IP       netip.Addr  `json:"ip"`
	PairedAt time.Time   `json:"paired_at"`
	State    DeviceState `json:"state"`
}

type DeviceState string

const (
	deviceIdle       DeviceState = "disconnected"
	deviceConnected  DeviceState = "connected"
	deviceConnecting DeviceState = "connecting"
	devicePairing    DeviceState = "pairing"
	deviceRejected   DeviceState = "unpaired"
)

func (c *Client) Devices() []DeviceStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	ips := slices.SortedFunc(maps.Keys(c.devices), netip.Addr.Compare)
	result := make([]DeviceStatus, 0, len(ips))
	for _, ip := range ips {
		device := c.devices[ip]
		result = append(result, DeviceStatus{IP: ip, Alias: device.Alias, PairedAt: device.PairedAt, State: c.deviceStateLocked(ip)})
	}
	return result
}

func (c *Client) deviceStateLocked(ip netip.Addr) DeviceState {
	switch {
	case c.pair != nil && c.pair.ip == ip:
		return devicePairing
	case c.rejected[ip]:
		return deviceRejected
	case c.controls[ip] == nil:
		return deviceIdle
	default:
		select {
		case <-c.controls[ip].ready:
			return deviceConnected
		default:
			return deviceConnecting
		}
	}
}

// DeleteDevice forgets a pairing locally and closes its control session.
func (c *Client) DeleteDevice(ctx context.Context, ip netip.Addr) error {
	_, end, err := c.begin(ctx)
	if err != nil {
		return err
	}
	defer end()
	c.mu.Lock()
	if _, ok := c.devices[ip]; !ok {
		c.mu.Unlock()
		return ErrDeviceNotFound
	}
	if c.pair != nil && c.pair.ip == ip {
		c.mu.Unlock()
		return ErrPairingInProgress
	}
	devices := maps.Clone(c.devices)
	control := c.controls[ip]
	c.mu.Unlock()
	delete(devices, ip)
	if err := storage.Save(c.dir, devices); err != nil {
		return fmt.Errorf("%w: %w", ErrStorage, err)
	}
	if control != nil {
		control.NetConn().Close()
		<-control.done
	}
	c.mu.Lock()
	c.devices = devices
	delete(c.rejected, ip)
	delete(c.generations, ip)
	c.mu.Unlock()
	return nil
}

// SetAlias updates a saved device without interrupting its control session.
func (c *Client) SetAlias(ctx context.Context, ip netip.Addr, alias string) error {
	alias, err := normalizeAlias(alias)
	if err != nil {
		return err
	}
	_, end, err := c.begin(ctx)
	if err != nil {
		return err
	}
	defer end()
	c.mu.Lock()
	device, exists := c.devices[ip]
	if !exists {
		c.mu.Unlock()
		return ErrDeviceNotFound
	}
	if c.pair != nil && c.pair.ip == ip {
		c.mu.Unlock()
		return ErrPairingInProgress
	}
	if device.Alias == alias {
		c.mu.Unlock()
		return nil
	}
	devices := maps.Clone(c.devices)
	c.mu.Unlock()
	device.Alias = alias
	devices[ip] = device
	if err := storage.Save(c.dir, devices); err != nil {
		return fmt.Errorf("%w: %w", ErrStorage, err)
	}
	c.mu.Lock()
	c.devices = devices
	c.mu.Unlock()
	return nil
}

func normalizeAlias(alias string) (string, error) {
	alias = strings.TrimSpace(alias)
	if utf8.RuneCountInString(alias) > 48 || strings.ContainsFunc(alias, unicode.IsControl) {
		return "", ErrInvalidAlias
	}
	return alias, nil
}
