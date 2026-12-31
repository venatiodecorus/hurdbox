package daemon

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"

	"github.com/creack/pty"
	"github.com/venatiodecorus/hurdbox/internal/api"
	"github.com/venatiodecorus/hurdbox/internal/state"
	"github.com/venatiodecorus/hurdbox/internal/stream"
)

func (d *Daemon) execCell(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		d.error(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST required")
		return
	}
	var request api.ExecRequest
	if err := decodeJSON(r, &request); err != nil {
		d.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	command, cell, err := d.lifecycle.PrepareExec(id, request)
	if err != nil {
		d.error(w, http.StatusBadRequest, "exec_failed", err.Error())
		return
	}
	if request.TTY {
		d.execPTY(w, r, command, cell, request)
		return
	}
	d.execPipes(w, r, command, cell, request)
}

func (d *Daemon) execPipes(w http.ResponseWriter, r *http.Request, command *exec.Cmd, cell state.Cell, request api.ExecRequest) {
	stdin, err := command.StdinPipe()
	if err != nil {
		d.error(w, http.StatusInternalServerError, "exec_failed", err.Error())
		return
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		d.error(w, http.StatusInternalServerError, "exec_failed", err.Error())
		return
	}
	stderr, err := command.StderrPipe()
	if err != nil {
		d.error(w, http.StatusInternalServerError, "exec_failed", err.Error())
		return
	}
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := command.Start(); err != nil {
		d.error(w, http.StatusInternalServerError, "exec_failed", err.Error())
		return
	}
	connection, writer, err := upgradeStream(w)
	if err != nil {
		killProcess(command)
		return
	}
	defer connection.Close()
	d.lifecycle.ChangeSessions(cell.ID, 1)
	defer d.lifecycle.ChangeSessions(cell.ID, -1)
	_ = writer.WriteJSON(stream.Control, map[string]string{"session_id": randomID()})
	var output sync.WaitGroup
	output.Add(2)
	go func() { defer output.Done(); copyFrames(writer, stream.Output, stdout) }()
	go func() { defer output.Done(); copyFrames(writer, stream.Stderr, stderr) }()
	go d.readExecInput(connection, command, stdin, nil, request.TTY)
	err = waitWithDrain(command, &output)
	writeExit(writer, err)
}

func (d *Daemon) execPTY(w http.ResponseWriter, r *http.Request, command *exec.Cmd, cell state.Cell, request api.ExecRequest) {
	cols, rows := request.Cols, request.Rows
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	terminal, err := pty.StartWithSize(command, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
	if err != nil {
		d.error(w, http.StatusInternalServerError, "exec_failed", err.Error())
		return
	}
	defer terminal.Close()
	connection, writer, err := upgradeStream(w)
	if err != nil {
		killProcess(command)
		return
	}
	defer connection.Close()
	d.lifecycle.ChangeSessions(cell.ID, 1)
	defer d.lifecycle.ChangeSessions(cell.ID, -1)
	_ = writer.WriteJSON(stream.Control, map[string]string{"session_id": randomID()})
	var output sync.WaitGroup
	output.Add(1)
	go func() { defer output.Done(); copyFrames(writer, stream.Output, terminal) }()
	go d.readExecInput(connection, command, terminal, terminal, true)
	err = command.Wait()
	output.Wait()
	writeExit(writer, err)
}

func upgradeStream(w http.ResponseWriter) (net.Conn, *stream.Writer, error) {
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("streaming unsupported")
	}
	connection, rw, err := hijacker.Hijack()
	if err != nil {
		return nil, nil, err
	}
	if _, err := rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: hurdbox-stream\r\n\r\n"); err != nil {
		connection.Close()
		return nil, nil, err
	}
	if err := rw.Flush(); err != nil {
		connection.Close()
		return nil, nil, err
	}
	return connection, stream.NewWriter(connection), nil
}

func (d *Daemon) readExecInput(connection net.Conn, command *exec.Cmd, input io.Writer, terminal *os.File, tty bool) {
	defer func() {
		if closer, ok := input.(io.Closer); ok && !tty {
			_ = closer.Close()
		}
	}()
	for {
		frame, err := stream.Read(connection)
		if err != nil {
			killProcess(command)
			return
		}
		switch frame.Type {
		case stream.Stdin:
			if _, err := input.Write(frame.Payload); err != nil {
				killProcess(command)
				return
			}
		case stream.Resize:
			if terminal != nil {
				var size stream.ResizeMessage
				if stream.DecodeJSON(frame, &size) == nil && size.Cols > 0 && size.Rows > 0 {
					_ = pty.Setsize(terminal, &pty.Winsize{Cols: uint16(size.Cols), Rows: uint16(size.Rows)})
				}
			}
		case stream.CloseStdin:
			if closer, ok := input.(io.Closer); ok && !tty {
				_ = closer.Close()
			}
		case stream.Signal:
			var value struct {
				Signal int `json:"signal"`
			}
			if stream.DecodeJSON(frame, &value) == nil && value.Signal > 0 && command.Process != nil {
				_ = syscall.Kill(command.Process.Pid, syscall.Signal(value.Signal))
			}
		}
	}
}

func copyFrames(writer *stream.Writer, frameType byte, source io.Reader) {
	buffer := make([]byte, 32*1024)
	for {
		count, err := source.Read(buffer)
		if count > 0 {
			if writeErr := writer.Write(frameType, buffer[:count]); writeErr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func waitWithDrain(command *exec.Cmd, output *sync.WaitGroup) error {
	// These commands are ssh, so no local grandchild can hold the pipe write
	// ends open. Drain EOF before Wait is allowed to close the parent descriptors.
	output.Wait()
	return command.Wait()
}

func writeExit(writer *stream.Writer, err error) {
	code := 0
	if err != nil {
		code = 1
		var exitError *exec.ExitError
		if errors.As(err, &exitError) {
			code = exitError.ExitCode()
		}
	}
	_ = writer.WriteJSON(stream.Exit, stream.ExitMessage{ExitCode: code})
}

func killProcess(command *exec.Cmd) {
	if command == nil || command.Process == nil {
		return
	}
	pid := command.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	_ = command.Process.Kill()
}

func randomID() string {
	var data [6]byte
	if _, err := rand.Read(data[:]); err != nil {
		return strconv.Itoa(os.Getpid())
	}
	return hex.EncodeToString(data[:])
}
