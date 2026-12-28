package tokenstore

import (
	"testing"
	"time"
)

func TestFlightStatsTracksUnlimitedRequestsAndRelease(t *testing.T) {
	s, _ := Open("")
	tok, _ := s.Create("unlimited", 0, time.Time{}, nil, "", 0, 0)

	r1, err := s.Acquire(tok.ID)
	if err != nil {
		t.Fatalf("first Acquire: %v", err)
	}
	r2, err := s.Acquire(tok.ID)
	if err != nil {
		t.Fatalf("second Acquire: %v", err)
	}
	if current, peak := s.FlightStats(tok.ID); current != 2 || peak != 2 {
		t.Fatalf("FlightStats after Acquire=(%d,%d), want (2,2)", current, peak)
	}

	r1()
	if current, peak := s.FlightStats(tok.ID); current != 1 || peak != 2 {
		t.Fatalf("FlightStats after release=(%d,%d), want (1,2)", current, peak)
	}
	r1() // release must remain idempotent
	r2()
	if current, peak := s.FlightStats(tok.ID); current != 0 || peak != 2 {
		t.Fatalf("FlightStats after all releases=(%d,%d), want (0,2)", current, peak)
	}
	if got := s.InFlight(tok.ID); got != 0 {
		t.Fatalf("InFlight=%d after all releases, want 0", got)
	}
}

func TestFlightStatsHotAdjustAndLimitFailures(t *testing.T) {
	s, _ := Open("")
	tok, _ := s.Create("adjust", 0, time.Time{}, nil, "", 0, 0)

	release, err := s.Acquire(tok.ID)
	if err != nil {
		t.Fatalf("unlimited Acquire: %v", err)
	}
	if _, ok := s.SetLimits(tok.ID, 0, 1); !ok {
		t.Fatal("SetLimits should succeed")
	}
	if _, err := s.Acquire(tok.ID); err != ErrConcurrencyExceeded {
		t.Fatalf("hot-adjusted concurrency failure=%v, want %v", err, ErrConcurrencyExceeded)
	}
	if current, peak := s.FlightStats(tok.ID); current != 1 || peak != 1 {
		t.Fatalf("failed concurrency Acquire changed stats=(%d,%d), want (1,1)", current, peak)
	}
	release()

	if _, ok := s.SetLimits(tok.ID, 1, 0); !ok {
		t.Fatal("SetLimits RPM should succeed")
	}
	r1, err := s.Acquire(tok.ID)
	if err != nil {
		t.Fatalf("first RPM Acquire: %v", err)
	}
	r1()
	if _, err := s.Acquire(tok.ID); err != ErrRPMExceeded {
		t.Fatalf("RPM failure=%v, want %v", err, ErrRPMExceeded)
	}
	if current, peak := s.FlightStats(tok.ID); current != 0 || peak != 1 {
		t.Fatalf("failed RPM Acquire changed stats=(%d,%d), want (0,1)", current, peak)
	}
}
