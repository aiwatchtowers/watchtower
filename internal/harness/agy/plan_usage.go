package agy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/harness"
	"watchtower/internal/planusage"
)

// planUsageTimeout bounds one `agy usage --json`.
const planUsageTimeout = 10 * time.Second

// maxPlanUsageBytes bounds the answer that is read; the captured one is 1 KB.
const maxPlanUsageBytes = 1 << 20

// usageArgs is the reader's argv after the binary
// (testdata/l0/usage_json_signed_in.golden.json, usage_signed_out.txt).
var usageArgs = []string{"usage", "--json"}

// withPlanUsageTimeout is ctx bounded by planUsageTimeout. A test replaces
// it to let the deadline pass at a moment it chooses.
var withPlanUsageTimeout = func(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, planUsageTimeout)
}

// PlanUsageError is ReadPlanUsage's failure. Code is one of planusage's
// CodeFailed (agy did not start or ended with an error, which is also how it
// says that it is signed out), CodeFormat, CodeTimeout, CodeCancelled and
// CodeCLIMissing: a fixed word, with nothing agy printed.
type PlanUsageError struct{ Code string }

func (e *PlanUsageError) Error() string { return "agy usage: " + e.Code }

// UsageCode implements planusage.SourceError.
func (e *PlanUsageError) UsageCode() string { return e.Code }

var _ planusage.SourceError = (*PlanUsageError)(nil)

// ReadPlanUsage asks the installed agy for its account's limits: one bucket
// of 100 percent per window. It keeps no state and reads no credential:
// agy uses its own sign-in. A failure is a *PlanUsageError.
func (module) ReadPlanUsage(ctx context.Context, e harness.Env) ([]harness.UsageBucket, error) {
	bin, _ := setup{}.Binary(e)
	if bin == "" {
		return nil, &PlanUsageError{Code: planusage.CodeCLIMissing}
	}
	out, err := readPlanUsage(ctx, bin)
	if err != nil {
		return nil, err
	}
	return parsePlanUsage(out)
}

// readPlanUsage is what `agy usage --json` printed when it ended with exit 0.
// Its stderr goes to the null device. A child it left behind is killed; when
// that child held the output open, the answer is still whole.
func readPlanUsage(ctx context.Context, bin string) ([]byte, error) {
	ctx, cancel := withPlanUsageTimeout(ctx)
	defer cancel()
	out := &cappedOutput{left: maxPlanUsageBytes}
	cmd := exec.CommandContext(ctx, bin, usageArgs...)
	cmd.Env = append(aiconsent.OwnerEnv(os.Environ()), aiconsent.ChildEnv(ctx)...)
	cmd.Stdout = out
	err := runGroup(ctx, cmd)
	killGroup(cmd)
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		return nil, &PlanUsageError{Code: planusage.CodeCancelled}
	case ctx.Err() != nil:
		return nil, &PlanUsageError{Code: planusage.CodeTimeout}
	case out.over:
		return nil, &PlanUsageError{Code: planusage.CodeFormat}
	case err != nil && !errors.Is(err, exec.ErrWaitDelay):
		return nil, &PlanUsageError{Code: planusage.CodeFailed}
	}
	return out.data, nil
}

// cappedOutput keeps what is written to it until more than left bytes come;
// from then on it refuses, which closes the child's pipe.
type cappedOutput struct {
	data []byte
	left int
	over bool
}

func (c *cappedOutput) Write(p []byte) (int, error) {
	if len(p) > c.left {
		c.over = true
		return 0, errors.New("agy: the answer is too long")
	}
	c.left -= len(p)
	c.data = append(c.data, p...)
	return len(p), nil
}

// usageAnswer is what is read of the answer; every other field is dropped.
type usageAnswer struct {
	Status  string `json:"status"`
	Command struct {
		Name string `json:"name"`
		Data struct {
			Groups []struct {
				Buckets []struct {
					Window    string   `json:"window"`
					Remaining *float64 `json:"remaining_fraction"`
					Reset     *string  `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

// windowName is what a window may be called: it becomes a stored id, so it
// is a short plain word and never free text.
var windowName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)

// windows are the label and the length of the windows known by name; any
// other window is labelled with its own name and has no known length. "weekly"
// is agy's word; "5h" is a guess, no account with that window was seen.
var windows = map[string]struct {
	label  string
	length time.Duration
}{
	"weekly": {"Weekly", 7 * 24 * time.Hour},
	"5h":     {"5 hours", 5 * time.Hour},
}

// parsePlanUsage is the answer's windows, sorted by id. Several model groups
// can share a window: the one with the least left stands for it, on a tie
// the one that resets later. One bucket that cannot be read fails the whole
// answer, as in the Codex reader: leaving it out could hide the limit that
// is nearly used up. A bucket without a reset time has a zero ResetsAt.
func parsePlanUsage(raw []byte) ([]harness.UsageBucket, error) {
	unreadable := &PlanUsageError{Code: planusage.CodeFormat}
	var answer usageAnswer
	if json.Unmarshal(raw, &answer) != nil || answer.Status != "SUCCESS" || answer.Command.Name != "usage" {
		return nil, unreadable
	}
	byWindow := map[string]harness.UsageBucket{}
	for _, group := range answer.Command.Data.Groups {
		for _, b := range group.Buckets {
			if !windowName.MatchString(b.Window) || b.Remaining == nil || *b.Remaining < 0 || *b.Remaining > 1 {
				return nil, unreadable
			}
			bucket := harness.UsageBucket{ID: string(ID) + ":" + b.Window, Label: windows[b.Window].label,
				Used: 100 - 100**b.Remaining, Limit: 100, Window: windows[b.Window].length}
			if bucket.Label == "" {
				bucket.Label = b.Window
			}
			if b.Reset != nil {
				reset, err := time.Parse(time.RFC3339, *b.Reset)
				if err != nil {
					return nil, unreadable
				}
				bucket.ResetsAt = reset.UTC()
			}
			kept, ok := byWindow[b.Window]
			if !ok || bucket.Used > kept.Used || bucket.Used == kept.Used && bucket.ResetsAt.After(kept.ResetsAt) {
				byWindow[b.Window] = bucket
			}
		}
	}
	if len(byWindow) == 0 {
		return nil, unreadable
	}
	out := make([]harness.UsageBucket, 0, len(byWindow))
	for _, bucket := range byWindow {
		out = append(out, bucket)
	}
	slices.SortFunc(out, func(a, b harness.UsageBucket) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}
