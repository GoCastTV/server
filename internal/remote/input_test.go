package remote

import (
	"bytes"
	"errors"
	"strings"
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

func TestValidateReplace(t *testing.T) {
	tests := []struct {
		name string
		text string
		want error
	}{
		{"empty", "", nil},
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
			if got := validateReplace(test.text); !errors.Is(got, test.want) {
				t.Errorf("validateReplace(%q) = %v, want %v", test.text, got, test.want)
			}
		})
	}
}

func TestEditableField(t *testing.T) {
	long := strings.Repeat("a", maxEditableFieldBytes)
	tooLong := strings.Repeat("a", maxEditableFieldBytes+1)
	tests := []struct {
		name       string
		value      string
		start, end int32
		want       bool
	}{
		{"empty", "", 0, 0, true},
		{"existing", "existing", 8, 8, true},
		{"selection", "existing", 0, 8, true},
		{"unicode", "日本😀", 0, 3, true},
		{"max bytes", long, 0, maxEditableFieldBytes, true},
		{"too long", tooLong, 0, maxEditableFieldBytes + 1, false},
		{"newline", "a\nb", 1, 1, false},
		{"tab", "a\tb", 1, 1, false},
		{"control", "a\x00b", 1, 1, false},
		{"nel", "a\u0085b", 1, 1, false},
		{"line separator", "a\u2028b", 1, 1, false},
		{"paragraph separator", "a\u2029b", 1, 1, false},
		{"invalid utf8", string([]byte{0xff}), 0, 0, false},
		{"end beyond value", "ab", 0, 3, false},
		{"incoherent", "ab", 2, 1, false},
		{"negative start", "ab", -1, 1, false},
		{"negative end", "ab", 0, -1, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := editableField(test.value, test.start, test.end); got != test.want {
				t.Errorf("editableField(%q, %d, %d) = %t, want %t", test.value, test.start, test.end, got, test.want)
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

func TestTextMessageRange(t *testing.T) {
	msg := textMessageRange(0, 8, "new", 5, 68)
	edit := msg.GetRemoteImeBatchEdit()
	if edit.GetImeCounter() != 5 || edit.GetFieldCounter() != 68 {
		t.Fatalf("counters = %d/%d, want 5/68", edit.GetImeCounter(), edit.GetFieldCounter())
	}
	infos := edit.GetEditInfo()
	if len(infos) != 1 || infos[0].GetInsert() != 1 {
		t.Fatalf("edit info = %v, want one insert", infos)
	}
	status := infos[0].GetTextFieldStatus()
	if status.GetStart() != 0 || status.GetEnd() != 8 || status.GetValue() != "new" {
		t.Fatalf("status = start %d end %d value %q, want 0/8/\"new\"", status.GetStart(), status.GetEnd(), status.GetValue())
	}

	got, err := proto.MarshalOptions{Deterministic: true}.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{0xaa, 0x01, 0x11, 0x08, 0x05, 0x10, 0x44, 0x1a, 0x0b, 0x08, 0x01,
		0x12, 0x07, 0x10, 0x08, 0x1a, 0x03, 0x6e, 0x65, 0x77}
	if !bytes.Equal(got, want) {
		t.Fatalf("wire bytes = % x, want % x", got, want)
	}
}

func TestTextMessageRangeClear(t *testing.T) {
	status := textMessageRange(0, 8, "", 0, 0).GetRemoteImeBatchEdit().GetEditInfo()[0].GetTextFieldStatus()
	if status.GetStart() != 0 || status.GetEnd() != 8 || status.GetValue() != "" {
		t.Fatalf("status = start %d end %d value %q, want 0/8/\"\"", status.GetStart(), status.GetEnd(), status.GetValue())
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
