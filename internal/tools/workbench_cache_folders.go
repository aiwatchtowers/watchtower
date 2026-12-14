package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"watchtower/internal/db"
)

// ---- set_cache_folder --------------------------------------------------

// The two set_cache_folder actions.
const (
	cacheFolderActionAdd    = "add"
	cacheFolderActionRemove = "remove"
)

// CacheFolderRefusal is why a folder cannot be a cache: the engine's code
// and its text, shown verbatim.
type CacheFolderRefusal struct {
	Code, Message string
}

// CacheFolderRules is the worktree cleanup's cache folder rules
// (internal/sessioncleanup, spec 2026-12-13-worktree-cleanup-settings §3.2,
// §8.1). They are passed in because this package cannot import the engine
// (sessioncleanup → sessionstart → tools); every text comes from there, so
// the agent reads the words the CLI and the Desktop show. A nil func leaves
// set_cache_folder refusing every call.
type CacheFolderRules struct {
	// Clean is raw as a stored added path, or the refusal of a path that
	// can never be one (sessioncleanup.CleanCacheFolderPath). It reads no
	// file.
	Clean func(raw string) (string, *CacheFolderRefusal)
	// CheckAdd is nil when raw may be added to a workbench whose live
	// folders are folders, else its refusal (CheckCacheFolderAdd: the path
	// checks, then git in each folder).
	CheckAdd func(ctx context.Context, folders []string, raw string) *CacheFolderRefusal
	// IsKind reports whether name is a detected cache kind's name, in any
	// ASCII case (sessioncleanup.IsCacheKind).
	IsKind func(name string) bool
	// SamePath compares two paths as the rows' COLLATE NOCASE column does,
	// folding ASCII letters only (sessioncleanup.SameCacheFolderPath).
	SamePath func(a, b string) bool
	// DetectedRemoveRefusal refuses removing a detected kind.
	DetectedRemoveRefusal string
	// OwnerRowRemoveRefusal refuses removing the owner's row at path.
	OwnerRowRemoveRefusal func(path string) string
}

func (r CacheFolderRules) complete() bool {
	return r.Clean != nil && r.CheckAdd != nil && r.IsKind != nil && r.SamePath != nil &&
		r.DetectedRemoveRefusal != "" && r.OwnerRowRemoveRefusal != nil
}

// setCacheFolderArgs has no mode: the agent changes only the added rows,
// never the workbench's cleanup mode or a detected kind, and decodeStrict
// refuses any field not listed here.
type setCacheFolderArgs struct {
	Action string `json:"action" jsonschema:"add or remove"`
	Path   string `json:"path" jsonschema:"the folder, relative to the worktree root, like .derived or app/.cache"`
	Reason string `json:"reason" jsonschema:"one sentence: why this folder is (or is no longer) a cache"`
}

type cacheFolderAddResult struct {
	Path     string  `json:"path"`
	AddedBy  string  `json:"added_by"`
	Session  *string `json:"session"`
	AddedAt  string  `json:"added_at"`
	Existing bool    `json:"existing"`
}

type cacheFolderRemoveResult struct {
	Removed bool `json:"removed"`
}

// NewSetCacheFolder adds a folder to the bound workbench's cache list, or
// removes one an agent added (spec 2026-12-13-worktree-cleanup-settings
// §4.4). The automatic worktree cleanup deletes the listed folders in a
// finished session's worktree. An add is checked by rules.CheckAdd against
// the workbench's live folders and stored as the agent's, with the calling
// terminal session's title; the first writer of a path keeps its row. A
// remove deletes only an agent's row, in one statement, so an owner's row
// is never taken, even in a race.
func NewSetCacheFolder(rules CacheFolderRules) *Tool {
	return &Tool{
		Name: SetCacheFolderTool,
		Description: "Add a folder to this workbench's cache list, or remove one an agent added. Watchtower's " +
			"automatic worktree cleanup deletes the listed folders in a finished session's worktree, so add only a " +
			"folder your build regenerates. The path is relative to the worktree root; git must ignore it and track " +
			"nothing in it. Returns {path, added_by, session, added_at, existing} for an add (existing: true when " +
			"the path was already listed; the first writer's row stands) and {removed} for a remove (false when the " +
			"path was not on the list). A refusal's text says why. Detected folders and rows the owner added are " +
			"changed only by the owner, in Project setup. Applied immediately.",
		InputSchema: mustSchema[setCacheFolderArgs](SetCacheFolderTool),
		Access:      AccessWrite,
		Surfaces:    sessionToolSurfaces,
		Validate: func(_ context.Context, _ *db.DB, raw json.RawMessage) error {
			var a setCacheFolderArgs
			if err := decodeStrict(raw, &a); err != nil {
				return err
			}
			if err := validateEnum("action", a.Action, cacheFolderActionAdd, cacheFolderActionRemove); err != nil {
				return err
			}
			switch {
			case a.Action == "":
				return &ValidationError{Msg: "action is required: add or remove"}
			case strings.TrimSpace(a.Path) == "":
				return &ValidationError{Msg: "path is required"}
			case strings.TrimSpace(a.Reason) == "":
				return &ValidationError{Msg: "reason is required"}
			}
			return nil
		},
		Scope: func(ctx context.Context, d *db.DB, raw json.RawMessage, b Binding) error {
			var a setCacheFolderArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return &ValidationError{Msg: "invalid arguments"}
			}
			return checkCacheFolder(ctx, d, b, rules, a)
		},
		Execute: func(ctx context.Context, d *db.DB, call Call) (any, error) {
			var a setCacheFolderArgs
			if err := json.Unmarshal(call.Args, &a); err != nil {
				return nil, fmt.Errorf("decoding %s args: %w", SetCacheFolderTool, err)
			}
			// Scope ran on this call's binding just before; the path is
			// cleaned again (no file read) for the write.
			p, r := rules.Clean(a.Path)
			if a.Action == cacheFolderActionRemove {
				if r != nil {
					return nil, &ValidationError{Msg: r.Message}
				}
				removed, err := d.RemoveCacheFolder(ctx, call.Binding.WorkbenchID, p, true)
				if err != nil {
					return nil, err
				}
				return cacheFolderRemoveResult{Removed: removed}, nil
			}
			if r != nil {
				return nil, &ValidationError{Msg: r.Message}
			}
			label, err := callingSessionTitle(d, call.Binding)
			if err != nil {
				return nil, err
			}
			stored, existed, err := d.AddCacheFolder(ctx, call.Binding.WorkbenchID, db.CacheFolderRow{
				Path: p, State: db.CacheFolderAdded, AddedBy: db.CacheAddedByAgent, SessionLabel: label})
			if err != nil {
				return nil, err
			}
			if stored.State != db.CacheFolderAdded {
				// Another spelling of a kind the owner switched off (the
				// path compares without case): nothing was written.
				return nil, fmt.Errorf("%s is %s, a detected cache folder the owner switched off; nothing was saved",
					p, stored.Path)
			}
			return addResultOf(stored, existed), nil
		},
	}
}

// checkCacheFolder is a's refusal in b's workbench, or nil. Every refusal
// is a *ValidationError carrying the engine's text. An add runs the
// engine's git checks over the workbench's live folders; a remove refuses
// a detected kind and a row the owner added.
func checkCacheFolder(ctx context.Context, d *db.DB, b Binding, rules CacheFolderRules, a setCacheFolderArgs) error {
	wb, err := workbenchOf(ctx, d, b)
	if err != nil {
		return err
	}
	if !rules.complete() {
		return &ValidationError{Msg: SetCacheFolderTool + ": this process cannot check cache folders"}
	}
	if a.Action == cacheFolderActionRemove {
		return checkCacheFolderRemove(ctx, d, wb.ID, rules, a.Path)
	}
	folders, err := d.WorkbenchFolders(ctx, wb.ID, false)
	if err != nil {
		return err
	}
	paths := make([]string, 0, len(folders))
	for _, f := range folders {
		paths = append(paths, f.FolderPath)
	}
	if r := rules.CheckAdd(ctx, paths, a.Path); r != nil {
		return &ValidationError{Msg: r.Message}
	}
	return nil
}

// checkCacheFolderRemove refuses removing raw from workbench wbID when it is
// a detected kind's name, a path no row can have, or a row the owner added.
// A path not on the list is no refusal: the remove answers removed: false.
func checkCacheFolderRemove(ctx context.Context, d *db.DB, wbID int64, rules CacheFolderRules, raw string) error {
	// The kind check reads raw cleaned the way the engine's Clean does
	// before its own kind check, so `./node_modules/` is the kind too.
	if rules.IsKind(path.Clean(strings.TrimSpace(raw))) {
		return &ValidationError{Msg: rules.DetectedRemoveRefusal}
	}
	p, r := rules.Clean(raw)
	if r != nil {
		return &ValidationError{Msg: r.Message}
	}
	settings, err := d.WorktreeCleanup(ctx, wbID)
	if err != nil {
		return err
	}
	for _, row := range settings.Rows {
		// The same ASCII-only fold the delete's NOCASE column applies.
		if row.State == db.CacheFolderAdded && row.AddedBy == db.CacheAddedByOwner && rules.SamePath(row.Path, p) {
			return &ValidationError{Msg: rules.OwnerRowRemoveRefusal(row.Path)}
		}
	}
	return nil
}

// callingSessionTitle is the title of b's terminal session, read now: the
// row's "added by an agent · session X" line keeps it after the session is
// gone. "" (stored NULL, shown "an agent") when there is no session, or its
// row is gone or of another workbench; an error only for a failed read.
func callingSessionTitle(d *db.DB, b Binding) (string, error) {
	if b.TerminalSessionID == 0 {
		return "", nil
	}
	s, err := d.GetTerminalSession(b.TerminalSessionID)
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("loading terminal session %d: %w", b.TerminalSessionID, err)
	}
	if s.WorkbenchID.Int64 != b.WorkbenchID {
		return "", nil
	}
	return strings.TrimSpace(s.Title), nil
}

func addResultOf(row db.CacheFolderRow, existed bool) cacheFolderAddResult {
	out := cacheFolderAddResult{Path: row.Path, AddedBy: row.AddedBy, Existing: existed,
		AddedAt: row.CreatedAt.UTC().Format(time.RFC3339)}
	if row.SessionLabel != "" {
		label := row.SessionLabel
		out.Session = &label
	}
	return out
}
