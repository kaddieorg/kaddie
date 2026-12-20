package trigger

import (
	"fmt"
	"time"

	// The zone database is embedded so a distroless image can load any zone.
	_ "time/tzdata"

	"github.com/robfig/cron/v3"
)

var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// Schedule is a five-field cron line in one time zone.
type Schedule struct{ sched cron.Schedule }

// ParseSchedule parses a five-field cron line in an IANA zone (UTC when tz
// is empty).
func ParseSchedule(expr, tz string) (Schedule, error) {
	if tz == "" {
		tz = "UTC"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return Schedule{}, invalidf(InvalidSchedule, err, "timezone %q is not an IANA zone", tz)
	}
	s, err := cronParser.Parse(fmt.Sprintf("CRON_TZ=%s %s", loc.String(), expr))
	if err != nil {
		return Schedule{}, invalidf(InvalidSchedule, err, "cron %q: %v", expr, err)
	}
	return Schedule{sched: s}, nil
}

// Next is the first scheduled time after `after`, or the zero time when
// there is none.
func (s Schedule) Next(after time.Time) time.Time {
	if s.sched == nil {
		return time.Time{}
	}
	return s.sched.Next(after)
}
