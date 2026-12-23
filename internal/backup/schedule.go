package backup

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// schedule is the part of systemd's OnCalendar that the console accepts. The
// servers of projects hand it to systemd as it is; the root service for the
// state works it out itself, so that a change needs no unit file.
type schedule struct {
	days  [7]bool // time.Weekday
	mday  int     // 0: every day
	hours [24]bool
	min   int
	sec   int
}

var weekdays = map[string]int{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}

func parseSchedule(s string) (schedule, error) {
	bad := func() (schedule, error) {
		return schedule{}, fmt.Errorf("%w: the schedule %q is not understood; use hourly, daily, weekly, monthly or a time such as 03:00, Sun 04:30 or *-*-* 00/6:00:00", core.ErrInvalid, s)
	}
	switch strings.TrimSpace(s) {
	case "hourly":
		s = "*:00"
	case "", "daily":
		s = "00:00"
	case "weekly":
		s = "Mon 00:00"
	case "monthly":
		s = "*-*-01 00:00"
	}
	var out schedule
	f := strings.Fields(s)
	if len(f) == 0 || len(f) > 3 {
		return bad()
	}
	clock := f[len(f)-1]
	f = f[:len(f)-1]
	for d := range out.days {
		out.days[d] = true
	}
	if len(f) > 0 && strings.Contains(f[len(f)-1], "-") {
		md, ok := strings.CutPrefix(f[len(f)-1], "*-*-")
		if !ok {
			return bad()
		}
		if md != "*" {
			n, err := strconv.Atoi(md)
			if err != nil || n < 1 || n > 28 {
				return bad()
			}
			out.mday = n
		}
		f = f[:len(f)-1]
	}
	if len(f) > 1 {
		return bad()
	}
	if len(f) == 1 {
		out.days = [7]bool{}
		for _, part := range strings.Split(f[0], ",") {
			from, to, isRange := strings.Cut(part, "..")
			a, ok1 := weekdays[strings.ToLower(from)]
			b, ok2 := a, true
			if isRange {
				b, ok2 = weekdays[strings.ToLower(to)]
			}
			if !ok1 || !ok2 {
				return bad()
			}
			for d := a; ; d = (d + 1) % 7 {
				out.days[d] = true
				if d == b {
					break
				}
			}
		}
	}
	p := strings.Split(clock, ":")
	if len(p) != 2 && len(p) != 3 {
		return bad()
	}
	number := func(s string, below int) (int, bool) {
		n, err := strconv.Atoi(s)
		return n, err == nil && len(s) <= 2 && n >= 0 && n < below && s[0] != '+' && s[0] != '-'
	}
	for _, h := range strings.Split(p[0], ",") {
		start, step, repeats := strings.Cut(h, "/")
		first, every := 0, 24
		var ok bool
		if start == "*" {
			every = 1
		} else if first, ok = number(start, 24); !ok {
			return bad()
		}
		if repeats {
			if every, ok = number(step, 24); !ok || every == 0 {
				return bad()
			}
		}
		for i := first; i < 24; i += every {
			out.hours[i] = true
		}
	}
	var ok bool
	if out.min, ok = number(p[1], 60); !ok {
		return bad()
	}
	if len(p) == 3 {
		if out.sec, ok = number(p[2], 60); !ok {
			return bad()
		}
	}
	return out, nil
}

// next is the first time after t, in t's time zone.
func (s schedule) next(t time.Time) time.Time {
	y, m, d := t.Date()
	for i := range 400 {
		day := time.Date(y, m, d+i, 0, 0, 0, 0, t.Location())
		if !s.days[day.Weekday()] || s.mday != 0 && day.Day() != s.mday {
			continue
		}
		for h, on := range s.hours {
			if !on {
				continue
			}
			if at := time.Date(y, m, d+i, h, s.min, s.sec, 0, t.Location()); at.After(t) {
				return at
			}
		}
	}
	// A day of the month that is also a given weekday can be further away.
	return t.AddDate(1, 0, 0)
}

// overdue reports whether a backup that last succeeded at last, or never and
// was set up at since, should have succeeded again by now. How long it may be
// late grows with the interval: a server may be off for a night.
func overdue(sched string, last, since, now time.Time) bool {
	if last.IsZero() {
		last = since
	}
	if last.IsZero() {
		return false
	}
	s, err := parseSchedule(sched)
	if err != nil {
		// Set in the configuration, where systemd knows more than we do.
		s, _ = parseSchedule("daily")
	}
	due := s.next(last.In(now.Location()))
	late := min(max(s.next(due).Sub(due), 3*time.Hour), 24*time.Hour)
	return now.After(due.Add(late))
}
