// Package discovery finds local Android TV Remote services via DNS-SD.
package discovery

import (
	"context"
	"io"
	"log"
	"maps"
	"net/netip"
	"slices"
	"time"

	"github.com/hashicorp/mdns"
	"github.com/miekg/dns"
)

const (
	service     = "_androidtvremote2._tcp"
	timeout     = 3 * time.Second
	controlPort = 6466
	maxDevices  = 128
)

type Device struct {
	Name     string     `json:"name"`
	Hostname string     `json:"hostname"`
	IP       netip.Addr `json:"ip"`
}

// Discover browses advertised services without opening control or pairing sessions.
func Discover(ctx context.Context) ([]Device, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	entries := make(chan *mdns.ServiceEntry, 2*maxDevices)
	params := mdns.DefaultParams(service)
	params.DisableIPv6 = true
	params.Timeout = max(time.Until(deadline), time.Nanosecond)
	params.Entries = entries
	params.Logger = log.New(io.Discard, "", 0)

	// The library sends pointers it can still update while processing replies.
	// Read them only after the query has finished.
	err := mdns.QueryContext(ctx, params)
	close(entries)
	if err != nil {
		return nil, err
	}
	return collect(entries), nil
}

func collect(entries <-chan *mdns.ServiceEntry) []Device {
	devices := make(map[netip.Addr]Device)
	for entry := range entries {
		if len(devices) >= maxDevices || entry.Port != controlPort ||
			dns.CountLabel(entry.Name) != 4 || !dns.IsSubDomain(service+".local.", entry.Name) {
			continue
		}
		ip, ok := netip.AddrFromSlice(entry.AddrV4)
		if !ok {
			continue
		}
		ip = ip.Unmap()
		if !ip.Is4() || !ip.IsPrivate() {
			continue
		}
		if _, ok := devices[ip]; ok {
			continue
		}
		devices[ip] = Device{Name: instanceName(entry.Name), Hostname: entry.Host, IP: ip}
	}
	ips := slices.SortedFunc(maps.Keys(devices), netip.Addr.Compare)
	results := make([]Device, 0, len(ips))
	for _, ip := range ips {
		results = append(results, devices[ip])
	}
	return results
}

// PackDomainName decodes DNS escapes, including escaped dots in the instance label.
func instanceName(name string) string {
	var wire [255]byte
	n, err := dns.PackDomainName(name, wire[:], 0, nil, false)
	if err != nil || n < 2 || wire[0] == 0 {
		return "Chromecast"
	}
	return string(wire[1 : 1+int(wire[0])])
}
