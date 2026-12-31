package client

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/venatiodecorus/hurdbox/internal/stream"
	"golang.org/x/term"
)

type ExitError struct {
	Code    int
	Message string
}

func (e *ExitError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("remote command exited %d", e.Code)
}

// AttachTerminal connects a session to the current terminal until remote exit.
func AttachTerminal(session *Session, tty bool) error {
	defer session.Close()
	if tty {
		state, err := term.MakeRaw(int(os.Stdin.Fd()))
		if err != nil {
			return err
		}
		defer term.Restore(int(os.Stdin.Fd()), state)
		resize := make(chan os.Signal, 1)
		done := make(chan struct{})
		defer close(done)
		signal.Notify(resize, syscall.SIGWINCH)
		defer signal.Stop(resize)
		go func() {
			for {
				select {
				case <-done:
					return
				case <-resize:
					if cols, rows, err := term.GetSize(int(os.Stdin.Fd())); err == nil {
						_ = session.WriteJSON(stream.Resize, stream.ResizeMessage{Cols: cols, Rows: rows})
					}
				}
			}
		}()
	}
	go func() {
		buffer := make([]byte, 32*1024)
		for {
			count, err := os.Stdin.Read(buffer)
			if count > 0 {
				if writeErr := session.Write(stream.Stdin, buffer[:count]); writeErr != nil {
					return
				}
			}
			if err != nil {
				_ = session.Write(stream.CloseStdin, nil)
				return
			}
		}
	}()
	for {
		frame, err := session.Read()
		if err != nil {
			return err
		}
		switch frame.Type {
		case stream.Output:
			if _, err := os.Stdout.Write(frame.Payload); err != nil {
				return err
			}
		case stream.Stderr:
			if _, err := os.Stderr.Write(frame.Payload); err != nil {
				return err
			}
		case stream.Exit:
			var exit stream.ExitMessage
			if err := stream.DecodeJSON(frame, &exit); err != nil {
				return err
			}
			if exit.Error != "" {
				fmt.Fprintln(os.Stderr, "hurdbox:", exit.Error)
			}
			return &ExitError{Code: exit.ExitCode, Message: exit.Error}
		}
	}
}
