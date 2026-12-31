package events

import "testing"

func TestRingReplayAndGap(t *testing.T) {
	ring := NewRing(2)
	first := ring.Publish("one", "cell", nil)
	ring.Publish("two", "cell", nil)
	ring.Publish("three", "cell", nil)
	batch, missed, _ := ring.After(first.ID)
	if missed || len(batch) != 2 || batch[0].Type != "two" || batch[1].Type != "three" {
		t.Fatalf("replay = %+v, missed=%v", batch, missed)
	}
	ring.Publish("four", "cell", nil)
	batch, missed, _ = ring.After(first.ID)
	if !missed || len(batch) != 2 || batch[0].Type != "three" || batch[1].Type != "four" {
		t.Fatalf("gap replay = %+v, missed=%v", batch, missed)
	}
}

func TestRingNotification(t *testing.T) {
	ring := NewRing(1)
	_, _, changed := ring.After(0)
	ring.Publish("ready", "", nil)
	select {
	case <-changed:
	default:
		t.Fatal("publish did not notify waiters")
	}
}
