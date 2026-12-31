package stream

import (
	"bytes"
	"io"
	"testing"
)

func TestRoundTripAndConcurrentWriter(t *testing.T) {
	var buffer bytes.Buffer
	writer := NewWriter(&buffer)
	if err := writer.Write(Output, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteJSON(Resize, ResizeMessage{Cols: 120, Rows: 40}); err != nil {
		t.Fatal(err)
	}
	frame, err := Read(&buffer)
	if err != nil || frame.Type != Output || string(frame.Payload) != "hello" {
		t.Fatalf("output frame = %+v, %v", frame, err)
	}
	frame, err = Read(&buffer)
	if err != nil {
		t.Fatal(err)
	}
	var resize ResizeMessage
	if err := DecodeJSON(frame, &resize); err != nil || resize.Cols != 120 || resize.Rows != 40 {
		t.Fatalf("resize = %+v, %v", resize, err)
	}
	if _, err := Read(&buffer); err != io.EOF {
		t.Fatalf("end error = %v", err)
	}
}

func TestRejectsOversizedFrame(t *testing.T) {
	header := []byte{Output, 0x02, 0x00, 0x00, 0x01}
	if _, err := Read(bytes.NewReader(header)); err == nil {
		t.Fatal("expected oversized frame error")
	}
	if err := Write(io.Discard, Output, make([]byte, MaxFrameSize+1)); err == nil {
		t.Fatal("expected oversized write error")
	}
}

func TestTruncatedFrame(t *testing.T) {
	if _, err := Read(bytes.NewReader([]byte{Output, 0, 0, 0, 4, 'a'})); err == nil {
		t.Fatal("expected truncation error")
	}
}
