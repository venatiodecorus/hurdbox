package daemon

import (
	"net/http"
	"os"
	"path/filepath"

	"github.com/creack/pty"
	"github.com/venatiodecorus/hurdbox/internal/stream"
)

func (d *Daemon) attachRun(w http.ResponseWriter, r *http.Request, run *agentRun) {
	run.mu.Lock()
	if run.record.EndedAt == nil && run.attached {
		run.mu.Unlock()
		d.error(w, http.StatusConflict, "already_attached", "run already has an interactive client")
		return
	}
	owner := run.record.EndedAt == nil
	if owner {
		run.attached = true
	}
	subscriberID := run.nextSub
	run.nextSub++
	subscriber := make(chan stream.Frame, 128)
	run.subscribers[subscriberID] = subscriber
	record := run.record
	run.mu.Unlock()
	defer func() {
		run.mu.Lock()
		delete(run.subscribers, subscriberID)
		run.attached = false
		run.mu.Unlock()
	}()
	connection, writer, err := upgradeStream(w)
	if err != nil {
		return
	}
	defer connection.Close()
	_ = writer.WriteJSON(stream.Control, map[string]any{"run": record})
	logPath := filepath.Join(d.options.Scratch, "state", "cells", record.CellID, "logs", "agent.log")
	if file, err := os.Open(logPath); err == nil {
		buffer := make([]byte, 32*1024)
		for {
			count, readErr := file.Read(buffer)
			if count > 0 {
				if err := writer.Write(stream.Output, buffer[:count]); err != nil {
					file.Close()
					return
				}
			}
			if readErr != nil {
				break
			}
		}
		file.Close()
	}
	outputDone := make(chan struct{})
	go func() {
		defer close(outputDone)
		for {
			select {
			case frame := <-subscriber:
				if err := writer.Write(frame.Type, frame.Payload); err != nil {
					return
				}
			case <-run.done:
				for {
					select {
					case frame := <-subscriber:
						_ = writer.Write(frame.Type, frame.Payload)
					default:
						current := run.snapshot()
						code := 1
						if current.ExitCode != nil {
							code = *current.ExitCode
						}
						_ = writer.WriteJSON(stream.Exit, stream.ExitMessage{ExitCode: code, Error: current.Error})
						return
					}
				}
			}
		}
	}()
	go func() {
		<-outputDone
		_ = connection.Close()
	}()
	for {
		frame, err := stream.Read(connection)
		if err != nil {
			return
		}
		switch frame.Type {
		case stream.Stdin:
			if owner {
				run.mu.Lock()
				if run.terminal != nil && run.record.EndedAt == nil {
					_, _ = run.terminal.Write(frame.Payload)
				}
				run.mu.Unlock()
			}
		case stream.Resize:
			if owner {
				var size stream.ResizeMessage
				if stream.DecodeJSON(frame, &size) == nil && size.Cols > 0 && size.Rows > 0 {
					run.mu.Lock()
					if run.terminal != nil {
						_ = pty.Setsize(run.terminal, &pty.Winsize{Cols: uint16(size.Cols), Rows: uint16(size.Rows)})
					}
					run.mu.Unlock()
				}
			}
		}
	}
}
