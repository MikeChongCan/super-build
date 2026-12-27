package slots

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
)

func TestDecideTurn(t *testing.T) {
	const hour = time.Hour
	local := config.Settings{MaxTurn: hour, MaxBuilds: 1}
	off := config.Settings{MaxBuilds: 1}
	ci, nested, disabled := local, local, local
	ci.CI = true
	nested.SlotOwner = "outer"
	disabled.MaxBuilds = 0
	for _, tc := range []struct {
		name             string
		settings         config.Settings
		in               TurnInput
		limit            time.Duration
		machine, invalid bool
	}{
		{"default", local, TurnInput{}, hour, true, false},
		{"shorter", local, TurnInput{Timeout: time.Minute}, time.Minute, false, false},
		{"equal", local, TurnInput{Timeout: hour}, hour, false, false},
		{"longer", local, TurnInput{Timeout: 2 * hour}, 0, false, true},
		{"blank", local, TurnInput{Timeout: 2 * hour, Reason: " \n\x00 "}, 0, false, true},
		{"exception", local, TurnInput{Timeout: 2 * hour, Reason: "all tests", Alone: true, ProjectLimit: time.Minute}, 2 * hour, false, false},
		{"zero", local, TurnInput{TimeoutSet: true, Reason: "all tests"}, 0, false, true},
		{"project", local, TurnInput{ProjectLimit: time.Minute, Alone: true}, time.Minute, false, false},
		{"tie", local, TurnInput{ProjectLimit: hour}, hour, false, false},
		{"project above machine and alone", local, TurnInput{ProjectLimit: 2 * hour, Alone: true}, hour, true, false},
		{"project above machine", local, TurnInput{ProjectLimit: 2 * hour}, hour, true, false},
		{"project below machine", local, TurnInput{ProjectLimit: hour / 2}, hour / 2, false, false},
		{"project above machine in CI", ci, TurnInput{ProjectLimit: 2 * hour}, 2 * hour, false, false},
		{"alone above machine", config.Settings{MaxBuilds: 1, MaxTurn: time.Minute}, TurnInput{Alone: true}, time.Minute, true, false},
		{"CI", ci, TurnInput{Timeout: 2 * hour}, 2 * hour, false, false},
		{"nested", nested, TurnInput{}, 0, false, false},
		{"no line", disabled, TurnInput{TimeoutSet: true}, 0, false, false},
		{"unset", off, TurnInput{}, 0, false, false},
		{"old default", off, TurnInput{Alone: true}, 30 * time.Minute, false, false},
		{"old project", off, TurnInput{Alone: true, ProjectLimit: 2 * hour}, 2 * hour, false, false},
		{"old zero", off, TurnInput{TimeoutSet: true, ProjectLimit: hour}, hour, false, false},
		{"alone zero", off, TurnInput{TimeoutSet: true, Alone: true}, 0, false, true},
		{"too long", off, TurnInput{Reason: strings.Repeat("文", 201)}, 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecideTurn(&tc.settings, tc.in)
			if tc.invalid {
				if err == nil || model.NewResult("slot").Fail(err).ErrorCode != model.CodeUsage {
					t.Fatalf("expected usage error, got %v", err)
				}
				return
			}
			if err != nil || got.Limit != tc.limit || got.MachineLimit != tc.machine {
				t.Fatalf("turn %+v, err %v", got, err)
			}
		})
	}
	reason := strings.Repeat("文", 196) + "\nA\x1bB"
	got, err := DecideTurn(&local, TurnInput{Reason: "  " + reason + "\t"})
	if err != nil || got.Reason != strings.Repeat("文", 196)+" A B" {
		t.Fatalf("%q, %v", got.Reason, err)
	}
}

func TestTurnRecord(t *testing.T) {
	var r record
	if err := json.Unmarshal([]byte(`{"command":"spm test","project":"app","since":"2026-01-01T10:00:00Z","ci":false}`), &r); err != nil {
		t.Fatal(err)
	}
	base := "spm test in app since " + r.Since.Local().Format(time.TimeOnly)
	if r.String() != base || r.use().LimitSec != 0 || r.use().Reason != "" {
		t.Fatal(r)
	}
	r.Limit = 90 * time.Minute
	if r.String() != base+" (limit 1h30m0s)" {
		t.Fatal(r)
	}
	r.Reason = "why"
	if r.String() != base+" (limit 1h30m0s: why)" || r.use().LimitSec != 5400 {
		t.Fatal(r)
	}
}
