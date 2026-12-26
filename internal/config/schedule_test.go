package config

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func scheduleRaw(days []any, from, to string) map[string]any {
	m := map[string]any{"days": days, "from": from, "to": to}
	return m
}

func weekdayList(days ...time.Weekday) []time.Weekday { return days }

func TestParseScheduleValid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  any
		want Schedule
	}{
		{
			name: "weekday window",
			raw:  scheduleRaw([]any{"mon", "tue"}, "08:00", "18:00"),
			want: Schedule{Days: weekdayList(time.Monday, time.Tuesday), From: 480, To: 1080},
		},
		{
			name: "to 24:00",
			raw:  scheduleRaw([]any{"sun"}, "00:00", "24:00"),
			want: Schedule{Days: weekdayList(time.Sunday), From: 0, To: 1440},
		},
		{
			name: "from 24:00 is not valid",
			raw:  scheduleRaw([]any{"mon"}, "24:00", "06:00"),
			want: Schedule{Days: weekdayList(time.Monday), From: 1440, To: 360},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseSchedule(tt.raw)
			if tt.name == "from 24:00 is not valid" {
				if err == nil {
					t.Fatalf("ParseSchedule(%v) = %+v, nil error; want a ConfigError on schedule.from", tt.raw, got)
				}
				assertConfigErrorField(t, err, "schedule.from")
				return
			}
			if err != nil {
				t.Fatalf("ParseSchedule(%v) error: %v", tt.raw, err)
			}
			if !slices.Equal(got.Days, tt.want.Days) || got.From != tt.want.From || got.To != tt.want.To {
				t.Errorf("ParseSchedule(%v) = %+v, want days %v from %d to %d", tt.raw, got, tt.want.Days, tt.want.From, tt.want.To)
			}
			if got.Location == nil {
				t.Error("Location = nil, want the local zone when timezone is absent")
			} else if got.Location != time.Local {
				t.Errorf("Location = %v, want time.Local", got.Location)
			}
		})
	}
}

func TestParseScheduleLocation(t *testing.T) {
	t.Parallel()

	raw := scheduleRaw([]any{"mon"}, "08:00", "18:00")
	raw["timezone"] = "America/Guayaquil"
	got, err := ParseSchedule(raw)
	if err != nil {
		t.Fatalf("ParseSchedule error: %v", err)
	}
	if got.Location.String() != "America/Guayaquil" {
		t.Errorf("Location = %q, want America/Guayaquil", got.Location.String())
	}
}

func TestParseScheduleInvalid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		raw       any
		wantField string
		wantSub   string
	}{
		{name: "missing days", raw: map[string]any{"from": "08:00", "to": "18:00"}, wantField: "schedule.days"},
		{name: "empty days", raw: scheduleRaw([]any{}, "08:00", "18:00"), wantField: "schedule.days"},
		{name: "duplicate days", raw: scheduleRaw([]any{"mon", "mon"}, "08:00", "18:00"), wantField: "schedule.days"},
		{name: "uppercase day", raw: scheduleRaw([]any{"Mon"}, "08:00", "18:00"), wantField: "schedule.days"},
		{name: "unknown day", raw: scheduleRaw([]any{"monday"}, "08:00", "18:00"), wantField: "schedule.days"},
		{name: "non-string day", raw: scheduleRaw([]any{1}, "08:00", "18:00"), wantField: "schedule.days"},
		{name: "days not a list", raw: map[string]any{"days": "mon", "from": "08:00", "to": "18:00"}, wantField: "schedule.days"},
		{name: "missing from", raw: map[string]any{"days": []any{"mon"}, "to": "18:00"}, wantField: "schedule.from"},
		{name: "missing to", raw: map[string]any{"days": []any{"mon"}, "from": "08:00"}, wantField: "schedule.to"},
		{name: "from and to equal", raw: scheduleRaw([]any{"mon"}, "08:00", "08:00"), wantField: "schedule.to"},
		{name: "from bad format", raw: scheduleRaw([]any{"mon"}, "8:00", "18:00"), wantField: "schedule.from"},
		{name: "from hour out of range", raw: scheduleRaw([]any{"mon"}, "25:00", "18:00"), wantField: "schedule.from"},
		{name: "from unquoted number", raw: map[string]any{"days": []any{"mon"}, "from": 480, "to": "18:00"}, wantField: "schedule.from", wantSub: "quote"},
		{name: "to bad format", raw: scheduleRaw([]any{"mon"}, "08:00", "1800"), wantField: "schedule.to"},
		{name: "to 24:01", raw: scheduleRaw([]any{"mon"}, "08:00", "24:01"), wantField: "schedule.to"},
		{name: "bad timezone", raw: func() map[string]any {
			m := scheduleRaw([]any{"mon"}, "08:00", "18:00")
			m["timezone"] = "Mars/Olympus"
			return m
		}(), wantField: "schedule.timezone"},
		{name: "timezone not a string", raw: func() map[string]any { m := scheduleRaw([]any{"mon"}, "08:00", "18:00"); m["timezone"] = 5; return m }(), wantField: "schedule.timezone"},
		{name: "unknown key", raw: func() map[string]any { m := scheduleRaw([]any{"mon"}, "08:00", "18:00"); m["region"] = "x"; return m }(), wantField: "schedule", wantSub: "region"},
		{name: "block not a map", raw: "monday", wantField: "schedule"},
		{name: "block is a list", raw: []any{"mon"}, wantField: "schedule"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseSchedule(tt.raw)
			if got != nil {
				t.Errorf("ParseSchedule(%v) = %+v, want nil", tt.raw, got)
			}
			assertConfigErrorField(t, err, tt.wantField)
			if tt.wantSub != "" && !strings.Contains(err.Error(), tt.wantSub) {
				t.Errorf("error %q does not contain %q", err.Error(), tt.wantSub)
			}
		})
	}
}

func TestParseScheduleAbsent(t *testing.T) {
	t.Parallel()

	for _, raw := range []any{nil, map[string]any{}} {
		got, err := ParseSchedule(raw)
		if err != nil || got != nil {
			t.Errorf("ParseSchedule(%v) = %+v, %v; want nil, nil", raw, got, err)
		}
	}
}

func TestNewServiceConfigSchedule(t *testing.T) {
	t.Parallel()

	t.Run("absent block leaves Schedule nil", func(t *testing.T) {
		t.Parallel()
		cfg, err := NewServiceConfig(map[string]any{})
		if err != nil {
			t.Fatalf("NewServiceConfig: %v", err)
		}
		if cfg.Schedule != nil {
			t.Errorf("Schedule = %+v, want nil", cfg.Schedule)
		}
	})

	t.Run("valid block is parsed and not an extension", func(t *testing.T) {
		t.Parallel()
		cfg, err := NewServiceConfig(map[string]any{
			"schedule": scheduleRaw([]any{"mon", "tue"}, "08:00", "18:00"),
		})
		if err != nil {
			t.Fatalf("NewServiceConfig: %v", err)
		}
		if cfg.Schedule == nil {
			t.Fatal("Schedule = nil, want a parsed schedule")
		}
		if cfg.Schedule.From != 480 || cfg.Schedule.To != 1080 {
			t.Errorf("Schedule = %+v, want from 480 to 1080", cfg.Schedule)
		}
		if v, ok := cfg.ExtensionValue("schedule"); ok {
			t.Errorf("schedule leaked to extensions as %v", v)
		}
	})

	t.Run("invalid block is a ConfigError naming the field", func(t *testing.T) {
		t.Parallel()
		_, err := NewServiceConfig(map[string]any{
			"schedule": scheduleRaw([]any{"mon"}, "8:00", "18:00"),
		})
		assertConfigErrorField(t, err, "schedule.from")
	})
}

func utcLocation(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("UTC")
	if err != nil {
		t.Fatalf("LoadLocation UTC: %v", err)
	}
	return loc
}

func TestScheduleOpen(t *testing.T) {
	t.Parallel()

	utc := utcLocation(t)
	// 2026-12-25 is a Friday. 2026-12-26 Saturday, 2026-12-28 Monday.
	at := func(day, hour, min int) time.Time {
		return time.Date(2026, 12, day, hour, min, 0, 0, utc)
	}
	weekday := func(days ...time.Weekday) *Schedule {
		return &Schedule{Days: days, Location: utc}
	}

	tests := []struct {
		name string
		s    *Schedule
		now  time.Time
		want bool
	}{
		{name: "from inclusive", s: func() *Schedule { sc := weekday(time.Friday); sc.From, sc.To = 480, 1080; return sc }(), now: at(25, 8, 0), want: true},
		{name: "to exclusive", s: func() *Schedule { sc := weekday(time.Friday); sc.From, sc.To = 480, 1080; return sc }(), now: at(25, 18, 0), want: false},
		{name: "inside", s: func() *Schedule { sc := weekday(time.Friday); sc.From, sc.To = 480, 1080; return sc }(), now: at(25, 12, 30), want: true},
		{name: "before from", s: func() *Schedule { sc := weekday(time.Friday); sc.From, sc.To = 480, 1080; return sc }(), now: at(25, 7, 59), want: false},
		{name: "day not listed", s: func() *Schedule { sc := weekday(time.Friday); sc.From, sc.To = 480, 1080; return sc }(), now: at(26, 10, 0), want: false},
		{name: "overnight starts on listed day", s: func() *Schedule { sc := weekday(time.Friday); sc.From, sc.To = 1320, 360; return sc }(), now: at(25, 22, 0), want: true},
		{name: "overnight continues into unlisted day", s: func() *Schedule { sc := weekday(time.Friday); sc.From, sc.To = 1320, 360; return sc }(), now: at(26, 5, 0), want: true},
		{name: "overnight ends exclusive", s: func() *Schedule { sc := weekday(time.Friday); sc.From, sc.To = 1320, 360; return sc }(), now: at(26, 6, 0), want: false},
		{name: "overnight before start on listed day", s: func() *Schedule { sc := weekday(time.Friday); sc.From, sc.To = 1320, 360; return sc }(), now: at(25, 5, 0), want: false},
		{name: "overnight previous day unlisted does not open", s: func() *Schedule { sc := weekday(time.Friday); sc.From, sc.To = 1320, 360; return sc }(), now: at(25, 5, 0), want: false},
		{name: "nil schedule is always open", s: nil, now: at(26, 3, 0), want: true},
		{name: "to at midnight", s: func() *Schedule { sc := weekday(time.Friday); sc.From, sc.To = 480, 1440; return sc }(), now: at(25, 23, 59), want: true},
		{name: "to at midnight exclusive at midnight next day", s: func() *Schedule { sc := weekday(time.Friday); sc.From, sc.To = 480, 1440; return sc }(), now: at(26, 0, 0), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.s.Open(tt.now); got != tt.want {
				t.Errorf("Open(%v) = %v, want %v", tt.now, got, tt.want)
			}
		})
	}
}

func TestScheduleOpenInZone(t *testing.T) {
	t.Parallel()

	utc := utcLocation(t)
	// Friday 22:00-06:00 in America/Guayaquil (UTC-5, no DST) is
	// Saturday 03:00-11:00 UTC. Comparing wall-clock time in the zone.
	got, err := ParseSchedule(map[string]any{
		"days": []any{"fri"}, "from": "22:00", "to": "06:00", "timezone": "America/Guayaquil",
	})
	if err != nil {
		t.Fatalf("ParseSchedule: %v", err)
	}
	sat0500UTC := time.Date(2026, 12, 26, 10, 0, 0, 0, utc) // Sat 05:00 in Guayaquil
	if !got.Open(sat0500UTC) {
		t.Errorf("Open(%v) = false, want true (Fri 22:00-06:00 Guayaquil covers Sat 05:00 there)", sat0500UTC)
	}
	fri0500Gye := time.Date(2026, 12, 25, 10, 0, 0, 0, utc) // Fri 05:00 in Guayaquil
	if got.Open(fri0500Gye) {
		t.Errorf("Open(%v) = true, want false (before the Friday window opens)", fri0500Gye)
	}
}

func TestScheduleNextOpen(t *testing.T) {
	t.Parallel()

	utc := utcLocation(t)
	at := func(day, hour, min int) time.Time {
		return time.Date(2026, 12, day, hour, min, 0, 0, utc)
	}
	mk := func(days []time.Weekday, from, to int) *Schedule {
		return &Schedule{Days: days, From: from, To: to, Location: utc}
	}

	tests := []struct {
		name string
		s    *Schedule
		now  time.Time
		want time.Time
	}{
		{name: "closed before opening today", s: mk([]time.Weekday{time.Friday}, 480, 1080), now: at(25, 7, 0), want: at(25, 8, 0)},
		{name: "already open returns now", s: mk([]time.Weekday{time.Friday}, 480, 1080), now: at(25, 10, 0), want: at(25, 10, 0)},
		{name: "closed after today, next listed day", s: mk([]time.Weekday{time.Monday}, 480, 1080), now: at(25, 19, 0), want: at(28, 8, 0)},
		{name: "overnight closed after end, next week", s: mk([]time.Weekday{time.Friday}, 1320, 360), now: at(26, 7, 0), want: time.Date(2027, 1, 1, 22, 0, 0, 0, utc)},
		{name: "overnight open returns now", s: mk([]time.Weekday{time.Friday}, 1320, 360), now: at(26, 5, 0), want: at(26, 5, 0)},
		{name: "nil schedule returns now", s: nil, now: at(26, 5, 0), want: at(26, 5, 0)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.s.NextOpen(tt.now); !got.Equal(tt.want) {
				t.Errorf("NextOpen(%v) = %v, want %v", tt.now, got, tt.want)
			}
		})
	}
}

func TestValidateFrontMatterSchedule(t *testing.T) {
	t.Parallel()

	raw := map[string]any{
		"schedule": scheduleRaw([]any{"mon"}, "08:00", "18:00"),
	}
	cfg, err := NewServiceConfig(raw)
	if err != nil {
		t.Fatalf("NewServiceConfig: %v", err)
	}
	if warnings := ValidateFrontMatter(raw, cfg); len(warnings) != 0 {
		t.Errorf("ValidateFrontMatter(valid schedule) = %v, want no warnings", warnings)
	}

	bad := map[string]any{
		"schedule": func() map[string]any {
			m := scheduleRaw([]any{"mon"}, "08:00", "18:00")
			m["region"] = "x"
			return m
		}(),
	}
	cfg2, err := NewServiceConfig(map[string]any{"schedule": scheduleRaw([]any{"mon"}, "08:00", "18:00")})
	if err != nil {
		t.Fatalf("NewServiceConfig: %v", err)
	}
	found := false
	for _, w := range ValidateFrontMatter(bad, cfg2) {
		if w.Check == "unknown_sub_key" && w.Field == "schedule.region" {
			found = true
		}
	}
	if !found {
		t.Errorf("unknown schedule key drew no unknown_sub_key warning: %v", ValidateFrontMatter(bad, cfg2))
	}

	if ce, ok := errors.AsType[*ConfigError](err); !ok {
		_ = ce
	}
}
