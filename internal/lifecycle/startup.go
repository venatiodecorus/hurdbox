package lifecycle

import (
	"context"
	"fmt"
	"os"
	"time"
)

type startupTimerKey struct{}

type startupTimer struct {
	path  string
	start time.Time
	last  time.Time
}

func newStartupTimer(scratch, id string, start time.Time) *startupTimer {
	return &startupTimer{path: cellLog(scratch, id, "startup.log"), start: start, last: start}
}

func withStartupTimer(ctx context.Context, timer *startupTimer) context.Context {
	return context.WithValue(ctx, startupTimerKey{}, timer)
}

func startupMark(ctx context.Context, step string) {
	if timer, ok := ctx.Value(startupTimerKey{}).(*startupTimer); ok {
		timer.mark(step)
	}
}

func (t *startupTimer) mark(step string) {
	now := time.Now()
	line := fmt.Sprintf("%-20s %8.3fs  total %8.3fs\n", step, now.Sub(t.last).Seconds(), now.Sub(t.start).Seconds())
	t.last = now
	file, err := os.OpenFile(t.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	_, _ = file.WriteString(line)
}
