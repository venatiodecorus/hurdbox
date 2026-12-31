package daemon

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var logStreamName = regexp.MustCompile(`^[a-z0-9-]+$`)

func (d *Daemon) cellLogs(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodGet {
		d.error(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET required")
		return
	}
	if _, ok := d.cells.Get(id); !ok {
		d.error(w, http.StatusNotFound, "not_found", "cell not found: "+id)
		return
	}
	dir := filepath.Join(d.options.Scratch, "state", "cells", id, "logs")
	stream := r.URL.Query().Get("stream")
	if stream == "" {
		entries, err := os.ReadDir(dir)
		if err != nil && !os.IsNotExist(err) {
			d.error(w, http.StatusInternalServerError, "logs_failed", err.Error())
			return
		}
		streams := []string{}
		for _, entry := range entries {
			name := strings.TrimSuffix(entry.Name(), ".log")
			if !entry.IsDir() && logStreamName.MatchString(name) {
				streams = append(streams, name)
			}
		}
		d.json(w, http.StatusOK, map[string]any{"streams": streams})
		return
	}
	if !logStreamName.MatchString(stream) {
		d.error(w, http.StatusBadRequest, "bad_request", "invalid log stream name")
		return
	}
	path := filepath.Join(dir, stream+".log")
	file, err := os.Open(path)
	if err != nil {
		d.error(w, http.StatusNotFound, "not_found", "log stream not found: "+stream)
		return
	}
	defer file.Close()
	if r.URL.Query().Get("follow") != "1" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.Copy(w, file)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		d.error(w, http.StatusInternalServerError, "stream_unsupported", "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	reader := bufio.NewReader(file)
	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			data, _ := json.Marshal(map[string]string{"stream": stream, "line": strings.TrimSuffix(line, "\n")})
			if !writeSSE(w, "log", "", data) {
				return
			}
			flusher.Flush()
		}
		if err == nil {
			continue
		}
		if err != io.EOF {
			return
		}
		// Keep the reader at EOF and poll for appended data.
		select {
		case <-r.Context().Done():
			return
		case <-time.After(250 * time.Millisecond):
			info, statErr := file.Stat()
			if statErr != nil {
				return
			}
			offset, seekErr := file.Seek(0, io.SeekCurrent)
			if seekErr != nil {
				return
			}
			if info.Size() > offset {
				reader.Reset(file)
			}
		}
	}
}
