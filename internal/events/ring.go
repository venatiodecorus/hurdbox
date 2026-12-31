// Package events implements the daemon's replayable in-memory event ring.
package events

import (
	"sync"
	"time"
)

type Event struct {
	ID     uint64         `json:"id"`
	Type   string         `json:"type"`
	Time   time.Time      `json:"time"`
	CellID string         `json:"cell_id,omitempty"`
	Data   map[string]any `json:"data,omitempty"`
}

type Ring struct {
	mu      sync.Mutex
	cap     int
	nextID  uint64
	items   []Event
	changed chan struct{}
}

func NewRing(capacity int) *Ring {
	if capacity <= 0 {
		capacity = 4096
	}
	return &Ring{cap: capacity, nextID: 1, changed: make(chan struct{})}
}

func (r *Ring) Publish(eventType, cellID string, data map[string]any) Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	event := Event{ID: r.nextID, Type: eventType, Time: time.Now().UTC(), CellID: cellID, Data: data}
	r.nextID++
	r.items = append(r.items, event)
	if len(r.items) > r.cap {
		r.items = append([]Event(nil), r.items[len(r.items)-r.cap:]...)
	}
	close(r.changed)
	r.changed = make(chan struct{})
	return event
}

// After returns retained events after id. missed reports a replay gap.
// The returned channel closes on the next publish and prevents missed wakeups.
func (r *Ring) After(id uint64) (events []Event, missed bool, changed <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.items) > 0 && id > 0 && id+1 < r.items[0].ID {
		missed = true
	}
	for _, event := range r.items {
		if event.ID > id {
			events = append(events, event)
		}
	}
	return events, missed, r.changed
}
