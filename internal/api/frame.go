package api

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// ExecPort is the guest vsock port sbx root filesystems run non-interactive commands on.
const ExecPort = 1025

// ControlPort is the guest vsock port sbx-init takes requests from sbxd on. A request is one line, answered with one
// line: "shutdown" asks the guest to stop its processes, sync its disks and power off, and is answered "ok".
const ControlPort = 1026

// ExecProtocol is the HTTP upgrade protocol of a sandbox exec connection. After the upgrade the client sends an
// ExecRequest as one line of JSON, then both sides exchange frames (see WriteFrame) until the command exits.
const ExecProtocol = "sbx-exec"

// ShellProtoHeader is the shell upgrade response header that tells the client which protocol version the guest
// speaks: ShellFramed, or 1 for raw input from guests built before it.
const ShellProtoHeader = "Sbx-Shell-Proto"

// ShellFramed is the shell protocol version in which the client's side of the connection is framed, so it can carry
// terminal resizes as well as input. The guest's side stays raw terminal output.
const ShellFramed = 2

// Frame types. Stdin and Resize flow from the host to the guest; Stdout, Stderr and Exit from the guest to the host.
const (
	// FrameStdin carries input. An empty one closes the command's standard input.
	FrameStdin byte = 0
	// FrameStdout and FrameStderr carry a command's output.
	FrameStdout byte = 1
	FrameStderr byte = 2
	// FrameExit carries a command's exit status as a big-endian int32, and is the last frame of an exec.
	FrameExit byte = 3
	// FrameResize carries a terminal's new size as big-endian uint16 rows and columns.
	FrameResize byte = 4
)

// maxFrame bounds a frame's payload so a peer can't make the other side allocate arbitrarily much.
const maxFrame = 1 << 20

// ExecRequest is the command an exec connection runs. It runs as the image's user, with its environment, in Dir or
// else the image's working directory.
type ExecRequest struct {
	Args []string `json:"args"`
	Dir  string   `json:"dir,omitempty"`
	// Env adds variables ("NAME=value") to the image's environment.
	Env []string `json:"env,omitempty"`
}

// WriteFrame writes one frame: a type byte, a big-endian uint32 payload length and the payload.
func WriteFrame(w io.Writer, typ byte, payload []byte) error {
	if len(payload) > maxFrame {
		return fmt.Errorf("frame of %d bytes is too large", len(payload))
	}

	buf := make([]byte, 5+len(payload))
	buf[0] = typ
	binary.BigEndian.PutUint32(buf[1:5], uint32(len(payload)))
	copy(buf[5:], payload)

	_, err := w.Write(buf)

	return err
}

// ReadFrame reads one frame written by WriteFrame. It returns io.EOF only if the stream ended between frames.
func ReadFrame(r io.Reader) (typ byte, payload []byte, err error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}

	n := binary.BigEndian.Uint32(hdr[1:5])
	if n > maxFrame {
		return 0, nil, fmt.Errorf("frame of %d bytes is too large", n)
	}

	payload = make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}

		return 0, nil, err
	}

	return hdr[0], payload, nil
}

// ResizePayload encodes a terminal size for a FrameResize.
func ResizePayload(rows, cols uint16) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint16(b[0:2], rows)
	binary.BigEndian.PutUint16(b[2:4], cols)

	return b
}

// ParseResize decodes a FrameResize payload.
func ParseResize(b []byte) (rows, cols uint16, err error) {
	if len(b) != 4 {
		return 0, 0, fmt.Errorf("resize frame has %d bytes, want 4", len(b))
	}

	return binary.BigEndian.Uint16(b[0:2]), binary.BigEndian.Uint16(b[2:4]), nil
}

// ExitPayload encodes an exit status for a FrameExit.
func ExitPayload(code int) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, uint32(int32(code)))

	return b
}

// ParseExit decodes a FrameExit payload.
func ParseExit(b []byte) (int, error) {
	if len(b) != 4 {
		return 0, fmt.Errorf("exit frame has %d bytes, want 4", len(b))
	}

	return int(int32(binary.BigEndian.Uint32(b))), nil
}

// FrameWriter turns writes into frames of one type, so a framed stream can be the destination of io.Copy.
type FrameWriter struct {
	W    io.Writer
	Type byte
}

func (f FrameWriter) Write(p []byte) (int, error) {
	written := 0

	for len(p) > 0 {
		chunk := p[:min(len(p), 32<<10)]
		if err := WriteFrame(f.W, f.Type, chunk); err != nil {
			return written, err
		}

		written += len(chunk)
		p = p[len(chunk):]
	}

	return written, nil
}
