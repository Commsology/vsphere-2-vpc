package guestlink

import (
	"bytes"
	"strings"
	"testing"
)

func TestFrameRoundTrips(t *testing.T) {
	for _, f := range []Frame{
		{Type: TData, Disk: 2, Offset: 65536, Payload: []byte("hello")},
		{Type: TZero, Disk: 0, Offset: 1 << 40, Length: 1 << 20},
		{Type: TFlush, Offset: 7},
		{Type: THashBatch, Disk: 1, Offset: 10, Payload: bytes.Repeat([]byte{1}, 64)},
	} {
		var b bytes.Buffer
		if err := WriteFrame(&b, f); err != nil {
			t.Fatal(err)
		}
		got, err := ReadFrame(&b)
		if err != nil {
			t.Fatal(err)
		}
		if got.Type != f.Type || got.Disk != f.Disk || got.Offset != f.Offset || !bytes.Equal(got.Payload, f.Payload) {
			t.Fatalf("got %+v want %+v", got, f)
		}
		if f.Type == TZero && got.Length != f.Length {
			t.Fatalf("zero length %d want %d", got.Length, f.Length)
		}
	}
}

func TestReadFrameRefusesAnOversizedPayload(t *testing.T) {
	var b bytes.Buffer
	b.Write([]byte{byte(TData), 0, 0, 0, 0, 0, 0, 0, 0, 0})
	b.Write([]byte{0x7f, 0xff, 0xff, 0xff})
	if _, err := ReadFrame(&b); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("err = %v", err)
	}
}

func TestReadFrameRefusesAnUnknownType(t *testing.T) {
	b := bytes.NewReader(append([]byte{99}, make([]byte, 13)...))
	if _, err := ReadFrame(b); err == nil || !strings.Contains(err.Error(), "unknown frame type") {
		t.Fatalf("err = %v", err)
	}
}

func TestReadFrameReportsATruncatedPayload(t *testing.T) {
	var b bytes.Buffer
	_ = WriteFrame(&b, Frame{Type: TData, Payload: []byte("abcdef")})
	short := bytes.NewReader(b.Bytes()[:b.Len()-2])
	if _, err := ReadFrame(short); err == nil {
		t.Fatal("want an error")
	}
}
