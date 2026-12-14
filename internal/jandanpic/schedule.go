package jandanpic

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
)

// DefaultTimezone is the default IANA timezone for Publish Slots.
const DefaultTimezone = "Asia/Shanghai"

// DefaultPublishTimes defines the default daily Publish Slots:
// 8 daytime slots every 2 hours (09:00..23:00) plus 2 nighttime slots every 3 hours (02:00, 05:00).
var DefaultPublishTimes = []string{
	"02:00",
	"05:00",
	"09:00",
	"11:00",
	"13:00",
	"15:00",
	"17:00",
	"19:00",
	"21:00",
	"23:00",
}

type clockSlot struct {
	hour   int
	minute int
	label  string
}

// Schedule computes daily Publish Slot times in a configured timezone.
type Schedule struct {
	loc   *time.Location
	slots []clockSlot
}

// ParseSchedule builds a Schedule from an IANA timezone name and a list of "HH:MM" 24-hour times.
func ParseSchedule(timezone string, rawTimes []string) (*Schedule, error) {
	tz := strings.TrimSpace(timezone)
	if tz == "" {
		tz = DefaultTimezone
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("load timezone %q: %w", tz, err)
	}
	if len(rawTimes) == 0 {
		return nil, errors.New("publish_times must contain at least one HH:MM slot")
	}

	seen := make(map[int]struct{}, len(rawTimes))
	slots := make([]clockSlot, 0, len(rawTimes))
	for _, raw := range rawTimes {
		slot, err := parseClockSlot(raw)
		if err != nil {
			return nil, err
		}
		key := slot.hour*60 + slot.minute
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		slots = append(slots, slot)
	}

	slices.SortFunc(slots, func(a, b clockSlot) int {
		return cmp.Compare(a.hour*60+a.minute, b.hour*60+b.minute)
	})

	return &Schedule{
		loc:   loc,
		slots: slots,
	}, nil
}

// DefaultSchedule returns the default Schedule (Asia/Shanghai, 10 daily slots).
func DefaultSchedule() *Schedule {
	sched, err := ParseSchedule(DefaultTimezone, DefaultPublishTimes)
	if err != nil {
		panic(fmt.Sprintf("invalid default schedule: %v", err))
	}
	return sched
}

// Location returns the timezone location of the schedule.
func (s *Schedule) Location() *time.Location {
	return s.loc
}

// Slots returns the sorted, deduplicated "HH:MM" labels.
func (s *Schedule) Slots() []string {
	out := make([]string, len(s.slots))
	for i, slot := range s.slots {
		out[i] = slot.label
	}
	return out
}

// Next returns the earliest Publish Slot strictly after after.
func (s *Schedule) Next(after time.Time) time.Time {
	local := after.In(s.loc)
	y, m, d := local.Date()

	for _, slot := range s.slots {
		candidate := time.Date(y, m, d, slot.hour, slot.minute, 0, 0, s.loc)
		if candidate.After(local) {
			return candidate
		}
	}

	first := s.slots[0]
	return time.Date(y, m, d+1, first.hour, first.minute, 0, 0, s.loc)
}

func parseClockSlot(raw string) (clockSlot, error) {
	s := strings.TrimSpace(raw)
	if len(s) != 5 || s[2] != ':' {
		return clockSlot{}, fmt.Errorf("invalid publish time %q: expected HH:MM (24-hour)", raw)
	}
	hour, err := strconv.Atoi(s[:2])
	if err != nil || hour < 0 || hour > 23 {
		return clockSlot{}, fmt.Errorf("invalid publish time %q: hour must be 00-23", raw)
	}
	minute, err := strconv.Atoi(s[3:])
	if err != nil || minute < 0 || minute > 59 {
		return clockSlot{}, fmt.Errorf("invalid publish time %q: minute must be 00-59", raw)
	}
	return clockSlot{
		hour:   hour,
		minute: minute,
		label:  s,
	}, nil
}
