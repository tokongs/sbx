package api

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

func TestFrames(t *testing.T) {
	var buf bytes.Buffer

	WriteFrame(&buf, FrameStdout, []byte("hello"))
	WriteFrame(&buf, FrameStdin, nil)
	WriteFrame(&buf, FrameResize, ResizePayload(50, 200))
	WriteFrame(&buf, FrameExit, ExitPayload(-1))

	if typ, p, err := ReadFrame(&buf); err != nil || typ != FrameStdout || string(p) != "hello" {
		t.Errorf("stdout frame = %d %q %v", typ, p, err)
	}

	if typ, p, err := ReadFrame(&buf); err != nil || typ != FrameStdin || len(p) != 0 {
		t.Errorf("empty stdin frame = %d %q %v", typ, p, err)
	}

	_, p, _ := ReadFrame(&buf)
	if rows, cols, err := ParseResize(p); err != nil || rows != 50 || cols != 200 {
		t.Errorf("resize = %d x %d, %v; want 50 x 200", rows, cols, err)
	}

	_, p, _ = ReadFrame(&buf)
	if code, err := ParseExit(p); err != nil || code != -1 {
		t.Errorf("exit = %d, %v; want -1", code, err)
	}

	if _, _, err := ReadFrame(&buf); !errors.Is(err, io.EOF) {
		t.Errorf("read at end = %v, want EOF", err)
	}

	// A frame cut short is an error, not a clean end.
	WriteFrame(&buf, FrameStdout, []byte("truncated"))
	buf.Truncate(buf.Len() - 2)

	if _, _, err := ReadFrame(&buf); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("truncated frame = %v, want ErrUnexpectedEOF", err)
	}

	// Lengths beyond the limit are refused before allocating.
	if _, _, err := ReadFrame(bytes.NewReader([]byte{1, 0xff, 0xff, 0xff, 0xff})); err == nil {
		t.Error("oversized frame was accepted")
	}
}

func TestFrameWriterSplitsLargeWrites(t *testing.T) {
	var buf bytes.Buffer

	data := bytes.Repeat([]byte("x"), 100<<10)
	if n, err := (FrameWriter{W: &buf, Type: FrameStdin}).Write(data); err != nil || n != len(data) {
		t.Fatalf("Write = %d, %v", n, err)
	}

	var got []byte

	for {
		typ, p, err := ReadFrame(&buf)
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil || typ != FrameStdin || len(p) > 32<<10 {
			t.Fatalf("frame %d of %d bytes, %v", typ, len(p), err)
		}

		got = append(got, p...)
	}

	if !bytes.Equal(got, data) {
		t.Error("frames don't reassemble into the written data")
	}
}
