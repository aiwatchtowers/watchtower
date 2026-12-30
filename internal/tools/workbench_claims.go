package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
	"unicode/utf8"

	"watchtower/internal/agentbus"
	"watchtower/internal/db"
)

type claimArgs struct {
	Key     string `json:"key" jsonschema:"the resource's name, 1-120 characters, case-insensitive, e.g. migration:00232 or file:cmd/actions_registry.go; it is a label, not a path"`
	Release bool   `json:"release,omitempty" jsonschema:"true to give up a claim you hold; omit to take it"`
	Note    string `json:"note,omitempty" jsonschema:"on a take: what you do with it, up to 300 characters; the next claimant sees it"`
	Reason  string `json:"reason" jsonschema:"one sentence: why this session takes or releases it"`
}

// errNoClaimSession refuses claim outside a Watchtower terminal session of
// the bound workbench: a claim needs a holder.
var errNoClaimSession = &ValidationError{Msg: "claim needs a Watchtower terminal session"}

// NewClaim takes or releases a named resource for this terminal session (spec
// 2026-12-13-agent-bus-design §4.3).
func NewClaim(sessionEnv func() string) *Tool {
	return &Tool{
		Name: "claim",
		Description: "Take a named resource (a migration number, a file, a lane) for this session so the other " +
			"agents of the workbench do not collide with you, or release it with release=true. One session holds a " +
			"key at a time: a second take is refused `held_by: #<session> “<title>” since <time> — <note>`, and " +
			"you can message that session. Taking a key you hold is a no-op. You release only your own claims " +
			"(`not_yours`); they are also released when you call finish_session, when the session is deleted, and " +
			"when its holder has no run and has shown no agent activity for 24 hours (a `merge:<branch>` claim: " +
			"10 minutes, counted from the take too). Applied immediately.",
		InputSchema: mustSchema[claimArgs]("claim"),
		Access:      AccessWrite,
		Surfaces:    sessionToolSurfaces,
		Validate: func(_ context.Context, _ *db.DB, raw json.RawMessage) error {
			var a claimArgs
			if err := decodeStrict(raw, &a); err != nil {
				return err
			}
			if _, err := agentbus.NormalizeKey(a.Key); err != nil {
				return refusalAsValidation(err)
			}
			if utf8.RuneCountInString(a.Note) > agentbus.MaxNoteRunes {
				return &ValidationError{Msg: fmt.Sprintf("note: at most %d characters", agentbus.MaxNoteRunes)}
			}
			return nil
		},
		// Scope refuses a held key before any audit row is written; Execute's
		// Take and Release decide again, for a claim that changed since.
		Scope: func(ctx context.Context, d *db.DB, raw json.RawMessage, b Binding) error {
			var a claimArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return &ValidationError{Msg: "invalid arguments"}
			}
			holder, err := claimHolder(ctx, d, b, sessionEnv)
			if err != nil {
				return err
			}
			key, err := agentbus.NormalizeKey(a.Key)
			if err != nil {
				return refusalAsValidation(err)
			}
			return refusalAsValidation(agentbus.Conflict(ctx, d, b.WorkbenchID, holder, key, a.Release))
		},
		Execute: func(ctx context.Context, d *db.DB, call Call) (any, error) {
			var a claimArgs
			if err := json.Unmarshal(call.Args, &a); err != nil {
				return nil, fmt.Errorf("decoding claim args: %w", err)
			}
			key, err := agentbus.NormalizeKey(a.Key)
			if err != nil {
				return nil, refusalAsValidation(err)
			}
			holder, err := claimHolder(ctx, d, call.Binding, sessionEnv)
			if err != nil {
				return nil, err
			}
			if a.Release {
				if err := agentbus.Release(ctx, d, call.Binding.WorkbenchID, holder, key); err != nil {
					return nil, refusalAsValidation(err)
				}
				return map[string]any{"key": key, "state": "released"}, nil
			}
			if err := agentbus.Take(ctx, d, call.Binding.WorkbenchID, holder, key, a.Note, time.Now()); err != nil {
				return nil, refusalAsValidation(err)
			}
			return map[string]any{"key": key, "state": "held"}, nil
		},
	}
}

// claimHolder is the calling terminal session of the bound workbench.
func claimHolder(ctx context.Context, d *db.DB, b Binding, sessionEnv func() string) (int64, error) {
	p, err := workbenchOf(ctx, d, b)
	if err != nil {
		return 0, err
	}
	session, err := terminalSessionOf(d, p.ID, sessionEnv)
	if err != nil {
		return 0, err
	}
	if !session.Valid {
		return 0, errNoClaimSession
	}
	return session.Int64, nil
}
