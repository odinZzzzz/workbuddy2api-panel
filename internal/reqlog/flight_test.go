package reqlog

import (
	"fmt"
	"strings"
	"testing"
)

func TestFlightBucketsBoundedAndReleasedOnce(t *testing.T) {
	r := New(Config{})
	defer r.Close()
	r.Begin()
	first := r.StartModel("cn:a", true)
	for i := 0; i < 320; i++ {
		r.StartModel(fmt.Sprintf("global:m-%d", i), false).Release()
	}
	r.StartModel(strings.Repeat("z", 2000), false).Release()
	first.Waiting()
	first.EndAttempt()
	first.Waiting()
	first.FirstFrame()
	if s := r.Snapshot().Inference; s.Waiting != 0 || s.Generating != 1 || s.Current != 1 {
		t.Fatalf("active: %+v", s)
	}
	first.Release()
	first.Release()
	if s := r.Snapshot().Inference; s.Waiting != 0 || s.Generating != 0 || s.Current != 0 || s.Peak != 2 {
		t.Fatalf("released: %+v", s)
	}
	r.Record(Event{Status: 200, OK: true})
	s := r.Snapshot()
	if len(s.Models) > 257 || s.GlobalKey.Current != 0 || s.GlobalKey.Peak != 1 || s.InFlight != 0 || s.InFlightPeak != 1 {
		t.Fatal("unbounded model map or unreleased counts")
	}
	for _, row := range s.Models {
		if row.Current != 0 || row.Peak != 1 || len(row.Model) > 160 {
			t.Fatalf("bad row %+v", row)
		}
	}
}
