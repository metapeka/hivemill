package hm

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDshTokensSumsSteps(t *testing.T) {
	log := filepath.Join(t.TempDir(), "s.dsh.log")
	body := `{"type":"session","sessionId":"session-1"}
{"type":"status","phase":"step_end","step":1,"usage":{"inputTokens":100,"outputTokens":10,"cacheReadTokens":1000,"totalTokens":1110}}
{"type":"status","phase":"step_end","step":2,"usage":{"inputTokens":50,"outputTokens":5,"cacheReadTokens":500,"totalTokens":555}}
{"type":"status","phase":"turn_end","reason":{"kind":"completed"}}
`
	if err := os.WriteFile(log, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got := dshTokens(log)
	if got.Input != 150 || got.Output != 15 || got.CacheRead != 1500 {
		t.Fatalf("tokens = %+v", got)
	}
}

func TestDshCostUsesPeakWindow(t *testing.T) {
	u := dshUsage{Input: 1_000_000, CacheRead: 1_000_000, Output: 1_000_000}
	peak := time.Date(2026, 11, 30, 2, 0, 0, 0, time.UTC) // a Monday, 01:00–04:00 UTC
	off := time.Date(2026, 11, 28, 2, 0, 0, 0, time.UTC)  // a Saturday, same hour
	if got := dshCost(u, peak); got < 1.505 || got > 1.507 {
		t.Fatalf("peak cost = %v, want 1.506", got)
	}
	if got := dshCost(u, off); got < 0.752 || got > 0.754 {
		t.Fatalf("off-peak cost = %v, want 0.753", got)
	}
}

func TestEmitNamesTheDshHarness(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	l := Log{Path: path}
	if err := l.Emit("session.started", &Run{Task: "T-1", Runtime: "dsh"}, Event{Role: "task"}); err != nil {
		t.Fatal(err)
	}
	if err := l.Emit("session.started", &Run{Task: "T-1"}, Event{Role: "task"}); err != nil {
		t.Fatal(err)
	}
	evs, err := l.Read()
	if err != nil || len(evs) != 2 {
		t.Fatalf("read: %v, %d events", err, len(evs))
	}
	if evs[0].Harness != "dsh" || evs[1].Harness != Harness {
		t.Fatalf("harnesses = %q, %q", evs[0].Harness, evs[1].Harness)
	}
}
