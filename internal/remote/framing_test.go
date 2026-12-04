package remote

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"testing"

	p "github.com/lucasmenendez/gocast-tv/internal/remote/protocol"
	"google.golang.org/protobuf/proto"
)

func TestFraming(t *testing.T) {
	msg := &p.Secret{Secret: bytes.Repeat([]byte{0xab}, 256)}
	var data bytes.Buffer
	for range 2 {
		if err := WriteMessage(&data, msg); err != nil {
			t.Fatal(err)
		}
	}
	r := bufio.NewReaderSize(&data, 16)
	for range 2 {
		var got p.Secret
		if err := ReadMessage(r, &got); err != nil || !proto.Equal(msg, &got) {
			t.Fatalf("frame validation failed: %v", err)
		}
	}
	for name, input := range map[string][]byte{
		"zero":             {0},
		"oversized":        binary.AppendUvarint(nil, maxFrame+1),
		"overflow":         bytes.Repeat([]byte{0xff}, 11),
		"truncated":        {3, 0x0a},
		"invalid protobuf": {1, 0xff},
	} {
		t.Run(name, func(t *testing.T) {
			if err := ReadMessage(bufio.NewReader(bytes.NewReader(input)), new(p.Secret)); err == nil {
				t.Fatal("invalid frame accepted")
			}
		})
	}
	if err := WriteMessage(shortWriter{}, msg); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("short write: %v", err)
	}
}

type shortWriter struct{}

func (shortWriter) Write(b []byte) (int, error) { return len(b) - 1, nil }

func TestClassifyPeerCertificateRejection(t *testing.T) {
	raw := errors.New("remote error: tls: unknown certificate")
	wrapped := fmt.Errorf("control negotiation: %w", raw)
	if err := classify(wrapped); !errors.Is(err, ErrPairingRequired) {
		t.Fatalf("classification: %v", err)
	}
	if err := classify(errors.New("tls: unknown certificate")); errors.Is(err, ErrPairingRequired) {
		t.Fatalf("classified a local error as peer rejection: %v", err)
	}
}
