// Package stream implements hurdbox's upgraded exec/attach frame protocol.
package stream

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"sync"
)

const (
	Stdin        byte = 'I'
	Resize       byte = 'R'
	CloseStdin   byte = 'C'
	Signal       byte = 'S'
	Output       byte = 'O'
	Stderr       byte = 'E'
	Exit         byte = 'X'
	Control      byte = 'J'
	MaxFrameSize      = 16 << 20
)

type Frame struct {
	Type    byte
	Payload []byte
}

type ResizeMessage struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

type ExitMessage struct {
	ExitCode int    `json:"exit_code"`
	Error    string `json:"error,omitempty"`
}

func Read(r io.Reader) (Frame, error) {
	var header [5]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return Frame{}, err
	}
	length := binary.BigEndian.Uint32(header[1:])
	if length > MaxFrameSize {
		return Frame{}, fmt.Errorf("frame type %q exceeds maximum size: %d", header[0], length)
	}
	frame := Frame{Type: header[0], Payload: make([]byte, length)}
	if _, err := io.ReadFull(r, frame.Payload); err != nil {
		return Frame{}, err
	}
	return frame, nil
}

func Write(w io.Writer, frameType byte, payload []byte) error {
	if len(payload) > MaxFrameSize {
		return fmt.Errorf("frame payload exceeds maximum size: %d", len(payload))
	}
	var header [5]byte
	header[0] = frameType
	binary.BigEndian.PutUint32(header[1:], uint32(len(payload)))
	if _, err := w.Write(header[:]); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

func WriteJSON(w io.Writer, frameType byte, value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return Write(w, frameType, payload)
}

func DecodeJSON(frame Frame, output any) error {
	if err := json.Unmarshal(frame.Payload, output); err != nil {
		return fmt.Errorf("decode %q frame: %w", frame.Type, err)
	}
	return nil
}

// Writer serializes frames from concurrent output and control producers.
type Writer struct {
	mu sync.Mutex
	w  io.Writer
}

func NewWriter(w io.Writer) *Writer { return &Writer{w: w} }

func (w *Writer) Write(frameType byte, payload []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return Write(w.w, frameType, payload)
}

func (w *Writer) WriteJSON(frameType byte, value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return w.Write(frameType, payload)
}
