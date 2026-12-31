package daemon

import (
	"bytes"
	"os/exec"
	"sync"
	"testing"

	"github.com/venatiodecorus/hurdbox/internal/stream"
)

func TestWaitWithDrainPreservesFastOutput(t *testing.T) {
	for i := 0; i < 20; i++ {
		command := exec.Command("sh", "-c", "printf final-line")
		stdout, err := command.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		var output sync.WaitGroup
		var buffer bytes.Buffer
		writer := stream.NewWriter(&buffer)
		output.Add(1)
		go func() {
			defer output.Done()
			copyFrames(writer, stream.Output, stdout)
		}()
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		if err := waitWithDrain(command, &output); err != nil {
			t.Fatal(err)
		}
		frame, err := stream.Read(&buffer)
		if err != nil || string(frame.Payload) != "final-line" {
			t.Fatalf("iteration %d lost output: frame=%q err=%v", i, frame.Payload, err)
		}
	}
}

func TestHistoryHasNoReplaySubscriberDuplication(t *testing.T) {
	run := &agentRun{changed: make(chan struct{})}
	run.appendOutput(stream.Output, []byte("before"))
	frames, next, _, ended, _ := run.historySince(0)
	if ended || next != 1 || len(frames) != 1 {
		t.Fatalf("initial history = %+v next=%d ended=%v", frames, next, ended)
	}
	run.appendOutput(stream.Output, []byte("after"))
	frames, next, _, _, _ = run.historySince(next)
	if next != 2 || len(frames) != 1 || string(frames[0].Payload) != "after" {
		t.Fatalf("appended history = %+v next=%d", frames, next)
	}
	frames, _, _, _, _ = run.historySince(next)
	if len(frames) != 0 {
		t.Fatalf("unexpected duplicate tail: %+v", frames)
	}
}

func TestHistoryBoundAndGapMarker(t *testing.T) {
	run := &agentRun{changed: make(chan struct{})}
	for range 3000 {
		run.appendOutput(stream.Output, make([]byte, 4096))
	}
	if run.historyBase == 0 || run.historySize > 8<<20+4096 {
		t.Fatalf("history not bounded: base=%d size=%d", run.historyBase, run.historySize)
	}
	_, _, _, _, gap := run.historySince(0)
	if !gap {
		t.Fatal("expected replay gap marker after trimming")
	}
}
