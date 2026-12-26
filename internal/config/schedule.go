package config

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sortie-ai/sortie/internal/typeutil"
)

// Schedule is the optional top-level working-hours block. A nil
// *Schedule means always open. Days holds the weekdays the window
// starts on. From and To are minutes since midnight in Location; To
// may be 1440 (24:00) and may be earlier than From, which crosses
// midnight. Location is the zone the wall-clock times are read in.
type Schedule struct {
	Days     []time.Weekday
	From     int
	To       int
	Location *time.Location
}

var scheduleWeekdays = map[string]time.Weekday{
	"sun": time.Sunday,
	"mon": time.Monday,
	"tue": time.Tuesday,
	"wed": time.Wednesday,
	"thu": time.Thursday,
	"fri": time.Friday,
	"sat": time.Saturday,
}

// ParseSchedule reads the raw value of the top-level schedule block.
// A nil value, or an empty mapping, returns (nil, nil): the schedule
// is absent and every hour is open. Any other value that is not a
// mapping, or that fails a rule below, returns a [*ConfigError]
// naming the field. days is required, non-empty, without duplicates,
// and holds only the lowercase names mon..sun. from and to are
// required HH:MM strings; to may be "24:00" and must differ from
// from. timezone is an optional IANA name and defaults to the local
// zone. Unknown keys are rejected.
func ParseSchedule(raw any) (*Schedule, error) {
	if raw == nil {
		return nil, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, &ConfigError{Field: "schedule", Message: "must be a mapping"}
	}
	if len(m) == 0 {
		return nil, nil
	}
	for key := range m {
		switch key {
		case "days", "from", "to", "timezone":
		default:
			return nil, &ConfigError{Field: "schedule", Message: "unknown key " + strconv.Quote(key) + " in schedule"}
		}
	}

	rawDays, present := m["days"]
	if !present || rawDays == nil {
		return nil, &ConfigError{Field: "schedule.days", Message: "is required"}
	}
	dayList, ok := rawDays.([]any)
	if !ok {
		return nil, &ConfigError{Field: "schedule.days", Message: "expected list, got " + typeutil.DescribeYAMLType(rawDays)}
	}
	if len(dayList) == 0 {
		return nil, &ConfigError{Field: "schedule.days", Message: "must list at least one day"}
	}
	seen := make(map[time.Weekday]bool, len(dayList))
	days := make([]time.Weekday, 0, len(dayList))
	for _, elem := range dayList {
		name, isString := elem.(string)
		if !isString {
			return nil, &ConfigError{Field: "schedule.days", Message: "each day must be a string such as \"mon\""}
		}
		day, known := scheduleWeekdays[name]
		if !known {
			return nil, &ConfigError{Field: "schedule.days", Message: "unknown day " + strconv.Quote(name) + "; use lowercase mon, tue, wed, thu, fri, sat, or sun"}
		}
		if seen[day] {
			return nil, &ConfigError{Field: "schedule.days", Message: "duplicate day " + strconv.Quote(name)}
		}
		seen[day] = true
		days = append(days, day)
	}
	slices.Sort(days)

	from, err := scheduleMinutes(m, "from", true)
	if err != nil {
		return nil, err
	}
	to, err := scheduleMinutes(m, "to", false)
	if err != nil {
		return nil, err
	}
	if from == to {
		return nil, &ConfigError{Field: "schedule.to", Message: "must differ from schedule.from"}
	}

	loc := time.Local
	if tzRaw, present := m["timezone"]; present && tzRaw != nil {
		name, isString := tzRaw.(string)
		if !isString {
			return nil, &ConfigError{Field: "schedule.timezone", Message: "expected string, got " + typeutil.DescribeYAMLType(tzRaw)}
		}
		name = strings.TrimSpace(name)
		if name == "" {
			loc = time.Local
		} else {
			loaded, loadErr := time.LoadLocation(name)
			if loadErr != nil {
				return nil, &ConfigError{Field: "schedule.timezone", Message: "unknown time zone " + strconv.Quote(name)}
			}
			loc = loaded
		}
	}

	return &Schedule{Days: days, From: from, To: to, Location: loc}, nil
}

// scheduleMinutes reads one required HH:MM field as minutes since
// midnight. Only a string is accepted: an unquoted 08:00 may be read
// by YAML as a number, so a non-string value is answered by asking
// for quotes rather than with a type name.
func scheduleMinutes(m map[string]any, key string, isFrom bool) (int, error) {
	field := "schedule." + key
	raw, present := m[key]
	if !present || raw == nil {
		return 0, &ConfigError{Field: field, Message: "is required"}
	}
	text, isString := raw.(string)
	if !isString {
		example := "08:00"
		if !isFrom {
			example = "18:00"
		}
		return 0, &ConfigError{Field: field, Message: "expected a quoted \"HH:MM\" time such as \"" + example + "\"; quote the value so YAML reads it as text"}
	}
	minutes, ok := parseScheduleClock(text, isFrom)
	if !ok {
		example := "08:00"
		if !isFrom {
			example = "18:00"
		}
		return 0, &ConfigError{Field: field, Message: "expected \"HH:MM\" such as \"" + example + "\""}
	}
	return minutes, nil
}

// parseScheduleClock parses one HH:MM clock reading. For the closing
// time, "24:00" reads as 1440; for the opening time it is rejected.
func parseScheduleClock(text string, isFrom bool) (int, bool) {
	if len(text) != 5 || text[2] != ':' {
		return 0, false
	}
	hour, ok1 := twoDigits(text[0], text[1])
	minute, ok2 := twoDigits(text[3], text[4])
	if !ok1 || !ok2 || minute > 59 {
		return 0, false
	}
	if hour == 24 && minute == 0 && !isFrom {
		return 1440, true
	}
	if hour > 23 {
		return 0, false
	}
	return hour*60 + minute, true
}

func twoDigits(a, b byte) (int, bool) {
	if a < '0' || a > '9' || b < '0' || b > '9' {
		return 0, false
	}
	return int(a-'0')*10 + int(b-'0'), true
}

func (s *Schedule) location() *time.Location {
	if s != nil && s.Location != nil {
		return s.Location
	}
	return time.Local
}

// Open reports whether now falls in the window, comparing wall-clock
// time in the schedule's zone. From is inclusive and To exclusive. A
// window with To earlier than From crosses midnight and belongs to
// the day it starts on. A nil schedule is always open.
func (s *Schedule) Open(now time.Time) bool {
	if s == nil || len(s.Days) == 0 {
		return true
	}
	local := now.In(s.location())
	minutes := local.Hour()*60 + local.Minute()
	if s.From < s.To {
		return slices.Contains(s.Days, local.Weekday()) && minutes >= s.From && minutes < s.To
	}
	// Crosses midnight: the early hours belong to the previous day.
	if minutes >= s.From {
		return slices.Contains(s.Days, local.Weekday())
	}
	if minutes < s.To {
		return slices.Contains(s.Days, local.AddDate(0, 0, -1).Weekday())
	}
	return false
}

// NextOpen returns the next instant at or after now at which the
// window is open. It returns now unchanged when the window is already
// open, and for a nil schedule. The result is in the schedule's zone.
func (s *Schedule) NextOpen(now time.Time) time.Time {
	if s == nil || len(s.Days) == 0 || s.Open(now) {
		return now
	}
	loc := s.location()
	local := now.In(loc)
	for add := 0; add <= 8; add++ {
		day := local.AddDate(0, 0, add)
		if !slices.Contains(s.Days, day.Weekday()) {
			continue
		}
		start := time.Date(day.Year(), day.Month(), day.Day(), s.From/60, s.From%60, 0, 0, loc)
		if start.After(local) {
			return start
		}
	}
	return now
}
