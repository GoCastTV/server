package discovery

import (
	"net"
	"net/netip"
	"reflect"
	"testing"

	"github.com/hashicorp/mdns"
)

func TestCollectFiltersAndDeduplicates(t *testing.T) {
	entries := make(chan *mdns.ServiceEntry, 7)
	entries <- &mdns.ServiceEntry{Name: `TV\. Cuarto._androidtvremote2._tcp.local.`, Host: "bedroom.local.", AddrV4: net.ParseIP("192.168.1.42"), Port: 6466}
	entries <- &mdns.ServiceEntry{Name: "Duplicate._androidtvremote2._tcp.local.", AddrV4: net.ParseIP("192.168.1.42"), Port: 6466}
	entries <- &mdns.ServiceEntry{Name: `Sal\195\179n._androidtvremote2._tcp.local.`, Host: "living.local.", AddrV4: net.ParseIP("192.168.1.38"), Port: 6466}
	entries <- &mdns.ServiceEntry{Name: "Public._androidtvremote2._tcp.local.", AddrV4: net.ParseIP("8.8.8.8"), Port: 6466}
	entries <- &mdns.ServiceEntry{Name: "WrongPort._androidtvremote2._tcp.local.", AddrV4: net.ParseIP("192.168.1.99"), Port: 8009}
	entries <- &mdns.ServiceEntry{Name: "IPv6._androidtvremote2._tcp.local.", AddrV4: net.ParseIP("fd00::1"), Port: 6466}
	entries <- &mdns.ServiceEntry{Name: "Other._googlecast._tcp.local.", AddrV4: net.ParseIP("192.168.1.90"), Port: 6466}
	close(entries)
	want := []Device{
		{Name: "Salón", Hostname: "living.local.", IP: netip.MustParseAddr("192.168.1.38")},
		{Name: "TV. Cuarto", Hostname: "bedroom.local.", IP: netip.MustParseAddr("192.168.1.42")},
	}
	if got := collect(entries); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
