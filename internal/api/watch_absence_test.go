package api

import (
	"testing"
	"time"
)

func TestAbsenceIsFresh(t *testing.T) {
	start := time.Date(2026, 1, 2, 3, 4, 5, 200, time.UTC)
	for _, tc := range []struct {
		name, mark, baseline string
		fresh                bool
	}{
		{"first snapshot after start", "2026-01-02T03:04:05.000000300Z", "2026-01-02T03:04:05.000000300Z", true},
		{"legacy stale", "2026-01-02T03:04:05Z", "2026-01-02T03:04:05Z", false},
		{"changed within second", "2026-01-02T03:04:05.000000100Z", "2026-01-02T03:04:05.000000001Z", true},
		{"unchanged stale", "2026-01-02T03:04:05.000000100Z", "2026-01-02T03:04:05.000000100Z", false},
		{"empty", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := absenceIsFresh(tc.mark, tc.baseline, start); got != tc.fresh {
				t.Fatalf("got %v", got)
			}
		})
	}
}
