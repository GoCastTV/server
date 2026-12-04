package identity

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"time"

	"github.com/lucasmenendez/gocast-tv/internal/storage"
)

type Identity struct {
	TLSCertificate tls.Certificate
	Certificate    *x509.Certificate
}

func Load(dataDir string) (*Identity, error) {
	return load(filepath.Join(dataDir, "identity"))
}

func load(dir string) (*Identity, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("identity path must be a directory")
	}
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	for _, path := range []string{certPath, keyPath} {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("credential must be a regular file: %s", path)
		}
	}
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, err
	}
	key, ok := pair.PrivateKey.(*rsa.PrivateKey)
	if !ok || key.N.BitLen() != 2048 || key.E != 65537 {
		return nil, errors.New("invalid RSA identity")
	}
	if err := key.Validate(); err != nil {
		return nil, err
	}
	now := time.Now()
	if now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) {
		return nil, errors.New("identity outside certificate validity period")
	}
	pair.Leaf = leaf
	return &Identity{pair, leaf}, nil
}

func Ensure(dataDir string) (*Identity, bool, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, false, err
	}
	info, err := os.Lstat(dataDir)
	if err != nil {
		return nil, false, err
	}
	if !info.IsDir() {
		return nil, false, errors.New("data path must be a directory")
	}
	dir := filepath.Join(dataDir, "identity")
	entries, err := os.ReadDir(dir)
	switch {
	case err == nil && len(entries) != 0:
		id, err := Load(dataDir)
		return id, false, err
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return nil, false, err
	}
	if info, err := os.Lstat(dir); err == nil && !info.IsDir() {
		return nil, false, errors.New("identity path must be a directory")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}
	for _, record := range []string{"device.json", storage.RegistryFile} {
		if _, err := os.Lstat(filepath.Join(dataDir, record)); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return nil, false, err
			}
			return nil, false, errors.New("device records exist without an identity")
		}
	}
	stage, err := os.MkdirTemp(dataDir, ".identity-")
	if err != nil {
		return nil, false, err
	}
	defer os.RemoveAll(stage)
	if err := generate(stage); err != nil {
		return nil, false, err
	}
	id, err := load(stage)
	if err != nil {
		return nil, false, err
	}
	if err := syncDir(stage); err != nil {
		return nil, false, err
	}
	// Darwin cannot rename a directory over an existing empty directory.
	if entries != nil {
		if err := os.Remove(dir); err != nil {
			return nil, false, err
		}
	}
	if err := os.Rename(stage, dir); err != nil {
		return nil, false, err
	}
	if err := syncDir(dataDir); err != nil {
		return nil, false, err
	}
	return id, true, nil
}

func generate(dir string) error {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	subject := make([]byte, 16)
	if _, err := rand.Read(subject); err != nil {
		return err
	}
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	limit.Sub(limit, big.NewInt(1))
	serial, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return err
	}
	serial.Add(serial, big.NewInt(1))
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "gocast-tv-" + hex.EncodeToString(subject)},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	cert, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	if err := writePEM(filepath.Join(dir, "cert.pem"), "CERTIFICATE", cert); err != nil {
		return err
	}
	return writePEM(filepath.Join(dir, "key.pem"), "PRIVATE KEY", private)
}

func writePEM(path, kind string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	err = pem.Encode(f, &pem.Block{Type: kind, Bytes: data})
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

func syncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}
