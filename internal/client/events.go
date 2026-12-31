package client

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/venatiodecorus/hurdbox/internal/events"
)

// Events subscribes to daemon events after the given event ID.
func (c *Client) Events(ctx context.Context, since uint64) (<-chan events.Event, error) {
	path := "/v1/events"
	if since > 0 {
		path += "?since=" + strconv.FormatUint(since, 10)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://hurdbox"+path, nil)
	if err != nil {
		return nil, err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, &APIError{Status: response.StatusCode, Message: response.Status}
	}
	out := make(chan events.Event, 32)
	go func() {
		defer close(out)
		defer response.Body.Close()
		scanner := bufio.NewScanner(response.Body)
		var event events.Event
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case strings.HasPrefix(line, "id: "):
				event.ID, _ = strconv.ParseUint(strings.TrimPrefix(line, "id: "), 10, 64)
			case strings.HasPrefix(line, "event: "):
				event.Type = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				_ = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event)
				select {
				case out <- event:
				case <-ctx.Done():
					return
				}
				event = events.Event{}
			}
		}
	}()
	return out, nil
}

type LogLine struct {
	Stream string `json:"stream"`
	Line   string `json:"line"`
}

func (c *Client) FollowLog(ctx context.Context, id, stream string) (<-chan LogLine, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"http://hurdbox/v1/cells/"+id+"/logs?stream="+stream+"&follow=1", nil)
	if err != nil {
		return nil, err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, &APIError{Status: response.StatusCode, Message: response.Status}
	}
	out := make(chan LogLine, 32)
	go func() {
		defer close(out)
		defer response.Body.Close()
		scanner := bufio.NewScanner(response.Body)
		for scanner.Scan() {
			line := scanner.Text()
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var entry LogLine
			if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &entry) == nil {
				select {
				case out <- entry:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out, nil
}
