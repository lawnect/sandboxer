package guestagent

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	payloads := []string{`{"a":1}`, strings.Repeat("x", 100_000), `{"한글":"가나다"}`}
	for _, p := range payloads {
		if err := WriteFrame(&buf, []byte(p), MaxFrameBytes); err != nil {
			t.Fatal(err)
		}
	}
	// 한 바이트씩 끊겨 와도 프레임 경계가 맞아야 한다.
	r := iotest.OneByteReader(&buf)
	for _, want := range payloads {
		got, err := ReadFrame(r, MaxFrameBytes)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Fatalf("frame mismatch: got %d bytes, want %d", len(got), len(want))
		}
	}
	if _, err := ReadFrame(r, MaxFrameBytes); err != io.EOF {
		t.Fatalf("clean end must be io.EOF, got %v", err)
	}
}

func TestFrameRejectsOversizeWithoutReadingBody(t *testing.T) {
	header := make([]byte, 4)
	binary.BigEndian.PutUint32(header, uint32(MaxFrameBytes+1))
	r := io.MultiReader(bytes.NewReader(header), iotest.ErrReader(errors.New("body must not be read")))
	if _, err := ReadFrame(r, MaxFrameBytes); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("expected ErrFrameTooLarge, got %v", err)
	}
	if err := WriteFrame(io.Discard, make([]byte, MaxFrameBytes+1), MaxFrameBytes); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("write of an oversize frame must fail, got %v", err)
	}
}

func TestFrameRejectsEmptyAndTruncated(t *testing.T) {
	if _, err := ReadFrame(bytes.NewReader([]byte{0, 0, 0, 0}), 100); err == nil {
		t.Fatal("a zero-length frame must be refused")
	}
	if _, err := ReadFrame(bytes.NewReader([]byte{0, 0, 0, 10, 'a'}), 100); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated body must be io.ErrUnexpectedEOF, got %v", err)
	}
	if _, err := ReadFrame(bytes.NewReader([]byte{0, 0}), 100); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated header must be io.ErrUnexpectedEOF, got %v", err)
	}
}

func TestChunkSizeFitsInFrame(t *testing.T) {
	// base64로 늘어난 조각과 JSON 겉이 프레임 상한 안에 충분히 들어가야 한다.
	if ChunkBytes*4/3+1024 > MaxFrameBytes {
		t.Fatal("a data chunk does not fit in one frame")
	}
}
