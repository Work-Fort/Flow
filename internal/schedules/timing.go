// SPDX-License-Identifier: Apache-2.0

// Package schedules runs Flow's centrally managed heartbeats: schedules that
// fire on a cron expression, an interval or once, and the agent wakes they
// (and other sources, such as chat mentions) queue for the agents' runners.
package schedules

import (
	"fmt"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/Work-Fort/Flow/internal/domain"
)

// MinInterval is the shortest interval a schedule may have.
const MinInterval = time.Second

var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// ParseCron parses a 5-field cron expression, evaluated in UTC. Descriptors
// (@daily) and time zone prefixes are refused.
func ParseCron(expr string) (cron.Schedule, error) {
	expr = strings.TrimSpace(expr)
	if strings.HasPrefix(expr, "@") || strings.HasPrefix(expr, "TZ=") || strings.HasPrefix(expr, "CRON_TZ=") {
		return nil, fmt.Errorf("%w: cron_expr must be 5 fields (minute hour day-of-month month day-of-week) in UTC", domain.ErrValidation)
	}
	if n := len(strings.Fields(expr)); n != 5 {
		return nil, fmt.Errorf("%w: cron_expr must have 5 fields, has %d", domain.ErrValidation, n)
	}
	sch, err := cronParser.Parse(expr)
	if err != nil {
		return nil, fmt.Errorf("%w: cron_expr: %v", domain.ErrValidation, err)
	}
	return sch, nil
}

// Validate checks that exactly one of CronExpr, Interval and RunAt is set and
// that it is valid.
func Validate(s *domain.Schedule) error {
	set := 0
	if strings.TrimSpace(s.CronExpr) != "" {
		set++
		if _, err := ParseCron(s.CronExpr); err != nil {
			return err
		}
	}
	if s.Interval != 0 {
		set++
		if s.Interval < MinInterval {
			return fmt.Errorf("%w: interval must be at least %s", domain.ErrValidation, MinInterval)
		}
	}
	if s.RunAt != nil && !s.RunAt.IsZero() {
		set++
	}
	if set != 1 {
		return fmt.Errorf("%w: exactly one of cron_expr, interval and run_at must be set", domain.ErrValidation)
	}
	return nil
}

// FirstRun is when s, enabled at now, fires first. It is nil for a disabled
// schedule and for a one-shot that has fired.
func FirstRun(s *domain.Schedule, now time.Time) *time.Time {
	if !s.Enabled {
		return nil
	}
	now = now.UTC()
	var t time.Time
	switch {
	case s.CronExpr != "":
		sch, err := ParseCron(s.CronExpr)
		if err != nil {
			return nil
		}
		t = sch.Next(now)
	case s.Interval > 0:
		t = now.Add(s.Interval)
	case s.RunAt != nil:
		if s.LastFiredAt != nil {
			return nil
		}
		t = s.RunAt.UTC()
	default:
		return nil
	}
	t = domain.NormalizeTimestamp(t)
	return &t
}

// NextRun is when s fires next after firing at now, or nil when it does not
// fire again. Runs missed while Flow was down are not caught up.
func NextRun(s *domain.Schedule, now time.Time) *time.Time {
	now = now.UTC()
	var t time.Time
	switch {
	case s.CronExpr != "":
		sch, err := ParseCron(s.CronExpr)
		if err != nil {
			return nil
		}
		t = sch.Next(now)
	case s.Interval > 0:
		t = now.Add(s.Interval)
		if s.NextRunAt != nil {
			// Keep the rhythm unless a whole interval was missed.
			if due := s.NextRunAt.Add(s.Interval); due.After(now) {
				t = due
			}
		}
	default:
		return nil
	}
	t = domain.NormalizeTimestamp(t)
	return &t
}
