package remote

import (
	"bytes"
	"errors"
	"testing"

	"google.golang.org/protobuf/proto"
)

func TestValidateText(t *testing.T) {
	tests := []struct {
		name string
		text string
		want error
	}{
		{"empty", "", ErrInvalidText},
		{"spaces only", "   ", ErrInvalidText},
		{"tab only", "\t", ErrInvalidText},
		{"tab inside", "a\tb", ErrInvalidText},
		{"newline", "\n", ErrInvalidText},
		{"nul", "\x00", ErrInvalidText},
		{"nel", "\u0085", ErrInvalidText},
		{"line separator", "\u2028", ErrInvalidText},
		{"paragraph separator", "\u2029", ErrInvalidText},
		{"invalid utf8", string([]byte{0xff}), ErrInvalidText},
		{"padded", " hello ", nil},
		{"accents", "El señor de los anillos", nil},
		{"cjk", "日本語", nil},
		{"emoji", "😀", nil},
		{"zwj", "a\u200Db", nil},
		{"zero width space", "a\u200Bb", nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := validateText(test.text); !errors.Is(got, test.want) {
				t.Errorf("validateText(%q) = %v, want %v", test.text, got, test.want)
			}
		})
	}
}

func TestTextMessage(t *testing.T) {
	msg := textMessage("hola", 5, 68)
	edit := msg.GetRemoteImeBatchEdit()
	if edit.GetImeCounter() != 5 || edit.GetFieldCounter() != 68 {
		t.Fatalf("counters = %d/%d, want 5/68", edit.GetImeCounter(), edit.GetFieldCounter())
	}
	infos := edit.GetEditInfo()
	if len(infos) != 1 || infos[0].GetInsert() != 1 {
		t.Fatalf("edit info = %v, want one insert", infos)
	}
	status := infos[0].GetTextFieldStatus()
	if status.GetStart() != 4 || status.GetEnd() != 4 || status.GetValue() != "hola" {
		t.Fatalf("status = start %d end %d value %q, want 4/4/\"hola\"", status.GetStart(), status.GetEnd(), status.GetValue())
	}

	got, err := proto.MarshalOptions{Deterministic: true}.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{0xaa, 0x01, 0x14, 0x08, 0x05, 0x10, 0x44, 0x1a, 0x0e, 0x08, 0x01,
		0x12, 0x0a, 0x08, 0x04, 0x10, 0x04, 0x1a, 0x04, 0x68, 0x6f, 0x6c, 0x61}
	if !bytes.Equal(got, want) {
		t.Fatalf("wire bytes = % x, want % x", got, want)
	}
}

func TestTextMessageEmoji(t *testing.T) {
	status := textMessage("😀", 0, 0).GetRemoteImeBatchEdit().GetEditInfo()[0].GetTextFieldStatus()
	if status.GetStart() != 1 || status.GetEnd() != 1 || status.GetValue() != "😀" {
		t.Fatalf("status = start %d end %d value %q, want 1/1/\"😀\"", status.GetStart(), status.GetEnd(), status.GetValue())
	}
}

func TestTextMessageOmitsDefaultCounters(t *testing.T) {
	got, err := proto.MarshalOptions{Deterministic: true}.Marshal(textMessage("x", 0, 0))
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{0xaa, 0x01, 0x0d, 0x1a, 0x0b, 0x08, 0x01, 0x12, 0x07,
		0x08, 0x01, 0x10, 0x01, 0x1a, 0x01, 0x78}
	if !bytes.Equal(got, want) {
		t.Fatalf("wire bytes = % x, want % x", got, want)
	}
}
