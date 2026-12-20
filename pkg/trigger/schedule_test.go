package trigger_test

import (
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/trigger"
)

func TestScheduleNextHonoursTheZone(t *testing.T) {
	s, err := trigger.ParseSchedule("30 9 * * *", "America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	after := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	got := s.Next(after)
	if want := time.Date(2026, 1, 15, 14, 30, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("09:30 New York (UTC-5 in January) is %s, got %s", want, got)
	}
	if again := s.Next(got); !again.Equal(got.Add(24 * time.Hour)) {
		t.Fatalf("the next after a fire is a day later, got %s", again)
	}
}

func TestScheduleDefaultsToUTC(t *testing.T) {
	s, err := trigger.ParseSchedule("0 */6 * * *", "")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := s.Next(time.Date(2026, 1, 1, 7, 0, 0, 0, time.UTC)), time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("got %s want %s", got, want)
	}
}
