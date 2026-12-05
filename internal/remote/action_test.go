package remote

import (
	"testing"
	"time"
)

func TestNormalizeConfigDefaults(t *testing.T) {
	got, err := normalizeConfig(Config{})
	if err != nil {
		t.Fatalf("normalizeConfig(Config{}) error = %v, want nil", err)
	}
	if got.QueueCapacity != 64 {
		t.Fatalf("default QueueCapacity = %d, want 64", got.QueueCapacity)
	}
	if got.ActionTTL != 3*time.Second {
		t.Fatalf("default ActionTTL = %s, want 3s", got.ActionTTL)
	}
}

func TestNormalizeConfigBounds(t *testing.T) {
	tests := []struct {
		name         string
		capacity     int
		ttl          time.Duration
		wantCapacity int
		wantTTL      time.Duration
		wantErr      bool
	}{
		{name: "zero values use defaults", capacity: 0, ttl: 0, wantCapacity: 64, wantTTL: 3 * time.Second},
		{name: "minimum capacity", capacity: 1, ttl: 3 * time.Second, wantCapacity: 1, wantTTL: 3 * time.Second},
		{name: "maximum capacity", capacity: 1024, ttl: 3 * time.Second, wantCapacity: 1024, wantTTL: 3 * time.Second},
		{name: "capacity below range", capacity: -1, ttl: 3 * time.Second, wantErr: true},
		{name: "capacity above range", capacity: 1025, ttl: 3 * time.Second, wantErr: true},
		{name: "minimum ttl", capacity: 64, ttl: 100 * time.Millisecond, wantCapacity: 64, wantTTL: 100 * time.Millisecond},
		{name: "maximum ttl", capacity: 64, ttl: 30 * time.Second, wantCapacity: 64, wantTTL: 30 * time.Second},
		{name: "ttl below range", capacity: 64, ttl: 99 * time.Millisecond, wantErr: true},
		{name: "ttl above range", capacity: 64, ttl: 30*time.Second + time.Nanosecond, wantErr: true},
		{name: "negative ttl", capacity: 64, ttl: -time.Second, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Config{
				Pairing:       10 * time.Second,
				QueueCapacity: tt.capacity,
				ActionTTL:     tt.ttl,
			}
			got, err := normalizeConfig(cfg)
			if (err != nil) != tt.wantErr {
				t.Fatalf("normalizeConfig(%+v) error = %v, want error %t", cfg, err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if got.QueueCapacity != tt.wantCapacity {
				t.Fatalf("QueueCapacity = %d, want %d", got.QueueCapacity, tt.wantCapacity)
			}
			if got.ActionTTL != tt.wantTTL {
				t.Fatalf("ActionTTL = %s, want %s", got.ActionTTL, tt.wantTTL)
			}
			if got.Pairing != cfg.Pairing {
				t.Fatalf("Pairing = %s, want %s (unrelated fields must be preserved)", got.Pairing, cfg.Pairing)
			}
		})
	}
}

func TestNewRejectsInvalidQueueConfig(t *testing.T) {
	if _, err := New(t.TempDir(), Config{QueueCapacity: 1025}); err == nil {
		t.Fatal("New accepted QueueCapacity 1025, want an error")
	}
	if _, err := New(t.TempDir(), Config{ActionTTL: 99 * time.Millisecond}); err == nil {
		t.Fatal("New accepted ActionTTL 99ms, want an error")
	}
}
