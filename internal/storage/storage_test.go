package storage

import (
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDeviceRegistryMigrationAndRemoval(t *testing.T) {
	dir := t.TempDir()
	pin := Pin([]byte("client"))
	devices, err := Load(dir, pin)
	if err != nil || len(devices) != 0 {
		t.Fatalf("empty registry: %v, %v", devices, err)
	}

	first := Device{
		IP:        netip.MustParseAddr("192.168.1.38"),
		ServerPin: Pin([]byte("first")),
		ClientPin: pin,
		PairedAt:  time.Now().UTC(),
	}
	legacy, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "device.json"), legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	devices, err = Load(dir, pin)
	if err != nil || len(devices) != 1 || devices[first.IP] != first {
		t.Fatalf("legacy migration: %v, %v", devices, err)
	}

	second := first
	second.IP = netip.MustParseAddr("192.168.1.39")
	second.ServerPin = Pin([]byte("second"))
	devices[second.IP] = second
	if err := Save(dir, devices); err != nil {
		t.Fatal(err)
	}
	devices, err = Load(dir, pin)
	if err != nil || len(devices) != 2 || devices[first.IP] != first || devices[second.IP] != second {
		t.Fatalf("reloaded registry: %v, %v", devices, err)
	}

	delete(devices, first.IP)
	if err := Save(dir, devices); err != nil {
		t.Fatal(err)
	}
	devices, err = Load(dir, pin)
	if err != nil || len(devices) != 1 || devices[second.IP] != second {
		t.Fatalf("after deleting legacy device: %v, %v", devices, err)
	}
	if _, err := Load(dir, Pin([]byte("other"))); err == nil {
		t.Fatal("wrong client identity was accepted")
	}

	delete(devices, second.IP)
	if err := Save(dir, devices); err != nil {
		t.Fatal(err)
	}
	devices, err = Load(dir, pin)
	if err != nil || len(devices) != 0 {
		t.Fatalf("empty persisted registry: %v, %v", devices, err)
	}
	path := filepath.Join(dir, RegistryFile)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("registry permissions: %v", info.Mode())
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, pin); err == nil {
		t.Fatal("corrupt registry was accepted")
	}
}
