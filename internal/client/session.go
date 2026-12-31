package client

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path/filepath"

	"github.com/venatiodecorus/hurdbox/internal/api"
	"github.com/venatiodecorus/hurdbox/internal/stream"
)

// Session is an upgraded, framed exec or attach connection.
type Session struct {
	connection net.Conn
	reader     *bufio.Reader
	writer     *stream.Writer
}

func (c *Client) Exec(id string, request api.ExecRequest) (*Session, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	return c.openStream("/v1/cells/"+url.PathEscape(id)+"/exec", body)
}

func (c *Client) AttachRun(id string) (*Session, error) {
	return c.openStream("/v1/runs/"+url.PathEscape(id)+"/attach", []byte("{}"))
}

func (c *Client) openStream(path string, body []byte) (*Session, error) {
	connection, err := net.Dial("unix", filepath.Join(c.Scratch, "daemon.sock"))
	if err != nil {
		return nil, err
	}
	if _, err := fmt.Fprintf(connection, "POST %s HTTP/1.1\r\nHost: hurdbox\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: Upgrade\r\nUpgrade: hurdbox-stream\r\n\r\n", path, len(body)); err != nil {
		connection.Close()
		return nil, err
	}
	if _, err := connection.Write(body); err != nil {
		connection.Close()
		return nil, err
	}
	reader := bufio.NewReader(connection)
	httpRequest, _ := http.NewRequest(http.MethodPost, "http://hurdbox"+path, bytes.NewReader(body))
	response, err := http.ReadResponse(reader, httpRequest)
	if err != nil {
		connection.Close()
		return nil, err
	}
	if response.StatusCode != http.StatusSwitchingProtocols {
		defer connection.Close()
		var failure api.ErrorResponse
		_ = json.NewDecoder(response.Body).Decode(&failure)
		response.Body.Close()
		message := failure.Error.Message
		if message == "" {
			message = response.Status
		}
		return nil, &APIError{Status: response.StatusCode, Code: failure.Error.Code, Message: message}
	}
	response.Body.Close()
	return &Session{connection: connection, reader: reader, writer: stream.NewWriter(connection)}, nil
}

func (s *Session) Read() (stream.Frame, error) { return stream.Read(s.reader) }

func (s *Session) Write(frameType byte, payload []byte) error {
	return s.writer.Write(frameType, payload)
}

func (s *Session) WriteJSON(frameType byte, value any) error {
	return s.writer.WriteJSON(frameType, value)
}

func (s *Session) Close() error { return s.connection.Close() }
