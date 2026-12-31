package daemon

import (
	"net/http"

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
	record := run.record
	run.mu.Unlock()
	defer func() {
		run.mu.Lock()
		run.attached = false
		run.mu.Unlock()
	}()
	connection, writer, err := upgradeStream(w)
	if err != nil {
		return
	}
	defer connection.Close()
	_ = writer.WriteJSON(stream.Control, map[string]any{"run": record})
	outputDone := make(chan struct{})
	go func() {
		defer close(outputDone)
		index := 0
		for {
			frames, next, changed, ended, gap := run.historySince(index)
			if gap {
				_ = writer.WriteJSON(stream.Control, map[string]any{"history_gap": true})
			}
			for _, frame := range frames {
				if err := writer.Write(frame.Type, frame.Payload); err != nil {
					return
				}
			}
			index = next
			if ended {
				current := run.snapshot()
				code := 1
				if current.ExitCode != nil {
					code = *current.ExitCode
				}
				_ = writer.WriteJSON(stream.Exit, stream.ExitMessage{ExitCode: code, Error: current.Error})
				return
			}
			select {
			case <-changed:
			case <-run.done:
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
				terminal := run.terminal
				input := run.input
				ended := run.record.EndedAt != nil
				run.mu.Unlock()
				if ended {
					continue
				}
				if terminal != nil {
					_, _ = terminal.Write(frame.Payload)
				} else if input != nil {
					_, _ = input.Write(frame.Payload)
				}
			}
		case stream.CloseStdin:
			if owner {
				run.closeStdin()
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
