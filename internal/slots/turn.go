package slots

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
)

type TurnInput struct {
	Timeout      time.Duration
	TimeoutSet   bool // distinguishes --timeout 0 from omission
	Reason       string
	Alone        bool
	ProjectLimit time.Duration
}

type Turn struct {
	Limit        time.Duration
	Reason       string
	MachineLimit bool
	fromEnv      bool
	aloneDefault bool
	// cut is the longer limit that max_turn replaced: of the project, or of --alone.
	cut time.Duration
}

func cleanReason(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return ' '
		}
		return r
	}, s))
}

// DecideTurn keeps the source of the limit even when two defaults have the same duration.
func DecideTurn(s *config.Settings, in TurnInput) (Turn, error) {
	t := Turn{Limit: in.Timeout, Reason: cleanReason(in.Reason)}
	if utf8.RuneCountInString(t.Reason) > 200 {
		return Turn{}, model.Errorf(model.CodeUsage, "--reason must be at most 200 characters")
	}
	capped := s.MaxTurn > 0 && s.MaxBuilds > 0 && !s.CI && s.SlotOwner == ""
	if in.TimeoutSet && in.Timeout == 0 {
		if capped {
			return Turn{}, model.Errorf(model.CodeUsage, "this Mac limits a turn to %s. --timeout must be positive", s.MaxTurn).Steps(model.TurnSteps()...)
		}
		if in.Alone {
			return Turn{}, model.Errorf(model.CodeUsage, "--alone requires a positive --timeout").
				Steps("Omit --timeout for the default limit or use --timeout 45m")
		}
	}
	if in.Timeout > 0 {
		if capped && in.Timeout > s.MaxTurn && t.Reason == "" {
			return Turn{}, model.Errorf(model.CodeUsage, "--timeout %s exceeds max_turn %s. A longer turn requires --reason", in.Timeout, s.MaxTurn).Steps(model.TurnSteps()...)
		}
		return t, nil
	}
	t.Limit = in.ProjectLimit
	if in.Alone {
		t.Limit = cmp.Or(t.Limit, DefaultAloneTimeout)
	}
	// Nobody asked for a longer turn here, so a longer default is cut and not refused.
	if capped && (t.Limit == 0 || t.Limit > s.MaxTurn) {
		return Turn{Limit: s.MaxTurn, Reason: t.Reason, MachineLimit: true, fromEnv: s.MaxTurnFromEnv, cut: t.Limit}, nil
	}
	t.aloneDefault = in.Alone
	return t, nil
}

func (t Turn) Announce(w io.Writer) {
	if t.cut > 0 {
		fmt.Fprintf(w, "super-build: %s limits this run to %s instead of %s. For more time use --timeout %ds --reason \"why it cannot be split\".\n",
			t.source(), t.Limit, t.cut, int(math.Ceil(t.cut.Seconds())))
	} else if t.MachineLimit {
		fmt.Fprintf(w, "super-build: %s limits this run to %s. For more time use %s.\n", t.source(), t.Limit, model.LongerTurn)
	} else if t.aloneDefault {
		fmt.Fprintf(w, "super-build: --alone limits this run to %s. Use --timeout to change it.\n", t.Limit)
	}
}

func (t Turn) source() string {
	if t.fromEnv {
		return "SUPER_BUILD_MAX_TURN"
	}
	return "[builds] max_turn"
}

func (t Turn) TimeoutError(message string) *model.Error {
	if t.MachineLimit {
		return model.Errorf(model.CodeTurnLimit, "stopped after %s, the limit for one turn on this Mac (%s). The command did not finish. This is not a build or test failure.", t.Limit, t.source()).Steps(model.TurnSteps()...)
	}
	return model.Errorf(model.CodeTimeout, "%s", message)
}

// WithTimeLimit covers all child processes in a turn.
func (t Turn) WithTimeLimit(ctx context.Context, what string) (context.Context, context.CancelFunc) {
	if t.Limit == 0 {
		return ctx, func() {}
	}
	return context.WithTimeoutCause(ctx, t.Limit, t.TimeoutError(fmt.Sprintf("%s was stopped after %s", what, t.Limit)))
}
