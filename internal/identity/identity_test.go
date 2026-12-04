package identity

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestEnsurePreservesIdentity(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "identity"), 0o700); err != nil {
		t.Fatal(err)
	}
	first, created, err := Ensure(dir)
	if err != nil || !created {
		t.Fatalf("first Ensure: created=%t, err=%v", created, err)
	}
	second, created, err := Ensure(dir)
	if err != nil || created {
		t.Fatalf("second Ensure: created=%t, err=%v", created, err)
	}
	if !bytes.Equal(first.Certificate.Raw, second.Certificate.Raw) {
		t.Fatal("identity changed")
	}
	key := filepath.Join(dir, "identity", "key.pem")
	info, err := os.Stat(key)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("key permissions: %v", info.Mode())
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Ensure(dir); err == nil {
		t.Fatal("partial identity was accepted")
	}
	if _, err := os.Stat(key); !os.IsNotExist(err) {
		t.Fatalf("partial identity was modified: %v", err)
	}
}
