package storage

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"time"
)

const RegistryFile = "devices.json"

type Device struct {
	Alias     string     `json:"alias,omitempty"`
	IP        netip.Addr `json:"ip"`
	ServerPin string     `json:"server_public_key_sha256"`
	ClientPin string     `json:"client_public_key_sha256"`
	PairedAt  time.Time  `json:"paired_at"`
}

func Pin(spki []byte) string {
	hash := sha256.Sum256(spki)
	return hex.EncodeToString(hash[:])
}

func Load(dir, clientPin string) (map[netip.Addr]Device, error) {
	devices := make(map[netip.Addr]Device)
	data, err := os.ReadFile(filepath.Join(dir, RegistryFile))
	if errors.Is(err, os.ErrNotExist) {
		legacy, err := loadLegacy(dir, clientPin)
		if err != nil {
			return nil, err
		}
		if legacy != nil {
			devices[legacy.IP] = *legacy
			if err := Save(dir, devices); err != nil {
				return nil, err
			}
		}
		return devices, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &devices); err != nil {
		return nil, err
	}
	if devices == nil {
		return nil, errors.New("invalid device registry")
	}
	for ip, d := range devices {
		if ip != d.IP || !valid(d, clientPin) {
			return nil, errors.New("invalid or incompatible device record")
		}
	}
	return devices, nil
}

func loadLegacy(dir, clientPin string) (*Device, error) {
	data, err := os.ReadFile(filepath.Join(dir, "device.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var d Device
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, err
	}
	if !valid(d, clientPin) {
		return nil, errors.New("invalid or incompatible legacy device record")
	}
	return &d, nil
}

func valid(d Device, clientPin string) bool {
	pin, err := hex.DecodeString(d.ServerPin)
	return err == nil && len(pin) == sha256.Size && hex.EncodeToString(pin) == d.ServerPin &&
		d.ClientPin == clientPin && d.IP.Is4() && d.IP.IsPrivate() && !d.PairedAt.IsZero()
}

func Save(dir string, devices map[netip.Addr]Device) error {
	f, err := os.CreateTemp(dir, ".devices-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(devices)
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, RegistryFile))
}
