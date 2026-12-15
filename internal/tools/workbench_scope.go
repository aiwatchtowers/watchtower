package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/db"
)

// WorkbenchContextType is the agent_actions.context_type of a workbench-bound
// proposal; context_id then holds the workbench id (newProposalRow/bindingOf).
// Exported so a reader outside this package (internal/mcp's actionVisible)
// need not hardcode the literal.
// The value is the pre-rename "project": it is persisted in agent_actions
// (spec 2026-10-02 A1).
const WorkbenchContextType = "project"

// workbenchOf loads the workbench the binding is bound to. A binding with no
// workbench, or a workbench deleted while the session runs, is a model-facing
// ValidationError — the latter always worded "workbench N no longer exists".
func workbenchOf(_ context.Context, d *db.DB, b Binding) (*db.Workbench, error) {
	if b.WorkbenchID == 0 {
		return nil, &ValidationError{Msg: "this tool works only in a workbench session (watchtower mcp --workbench N)"}
	}
	p, err := d.GetWorkbench(b.WorkbenchID)
	if errors.Is(err, db.ErrWorkbenchNotFound) || (err == nil && p == nil) {
		return nil, &ValidationError{Msg: fmt.Sprintf("workbench %d no longer exists", b.WorkbenchID)}
	}
	if err != nil {
		return nil, fmt.Errorf("loading workbench %d: %w", b.WorkbenchID, err)
	}
	return p, nil
}

// workbenchArgOf resolves the workbench a call of t runs in when t takes the
// workbench_id argument (AcceptsWorkbenchArg), and returns args without that
// argument — the tool's own decoders refuse unknown fields — and b bound to
// the workbench. A bound binding (a workbench session, a chat of a
// workbench's target, automation or ask) takes the argument absent or equal
// to its own and refuses another; an unbound chat must name one. The
// workbench must exist: "workbench N no longer exists" otherwise, at Propose
// and again at Apply (a chat row's pinned id). The reads marked
// seesChatWorkbench (list_targets, get_target, search_knowledge,
// get_knowledge_document) run in a bound chat as its workbench's session
// does — only that workbench's targets and folder files (ask #2118, PROJ-01,
// PROJ-08). Every other tool runs in a chat as in a chat with no workbench.
func workbenchArgOf(ctx context.Context, d *db.DB, t *Tool, args json.RawMessage, b Binding) (json.RawMessage, Binding, error) {
	if b.Surface == SurfaceOrchestrator {
		return orchestratorWorkbench(ctx, d, args, b)
	}
	if !t.AcceptsWorkbenchArg {
		// A goal chat's tools run on its target's workbench (GoalTargetID):
		// the session tools scope to it, as on the console.
		if !t.needsWorkbench && !t.seesChatWorkbench && KnownChatSurface(b.Surface) && b.GoalTargetID == 0 {
			b.WorkbenchID = 0
		}
		return args, b, nil
	}
	id, rest, err := splitWorkbenchArg(args)
	if err != nil {
		return nil, b, err
	}
	switch {
	case b.WorkbenchID != 0 && id != 0 && id != b.WorkbenchID:
		who := "this chat"
		if b.Surface == WorkbenchSurface {
			who = "this session"
		}
		return nil, b, &ValidationError{Msg: fmt.Sprintf("%s works on workbench %d: leave %s out or pass %d",
			who, b.WorkbenchID, workbenchIDArg, b.WorkbenchID)}
	case b.WorkbenchID == 0 && id == 0:
		return nil, b, &ValidationError{Msg: "name the workbench: call list_workbenches and pass its id as " + workbenchIDArg}
	case b.WorkbenchID == 0:
		b.WorkbenchID = id
	}
	if _, err := workbenchOf(ctx, d, b); err != nil {
		return nil, b, err
	}
	return rest, b, nil
}

// orchestratorWorkbench is workbenchArgOf on the orchestrator surface (spec
// 2026-12-09-watchman-orchestrator-design §6.2): every tool works on the
// conversation's workbench, which must still exist, and no call may name one,
// not even the bound one (its schema there shows no workbench_id).
func orchestratorWorkbench(ctx context.Context, d *db.DB, args json.RawMessage, b Binding) (json.RawMessage, Binding, error) {
	if trimmed := bytes.TrimSpace(args); len(trimmed) > 0 && string(trimmed) != "null" {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(args, &m); err != nil {
			return nil, b, &ValidationError{Msg: "arguments must be a JSON object"}
		}
		if _, ok := m[workbenchIDArg]; ok {
			return nil, b, &ValidationError{Msg: "this chat works on its own workbench only: leave " + workbenchIDArg + " out"}
		}
	}
	if b.WorkbenchID <= 0 {
		return nil, b, &ValidationError{Msg: "this chat's workbench no longer exists"}
	}
	if _, err := workbenchOf(ctx, d, b); err != nil {
		return nil, b, err
	}
	return args, b, nil
}

// withoutWorkbenchArg is s without its workbench_id property (and out of
// Required); s itself when it has none. s is never changed.
func withoutWorkbenchArg(s *jsonschema.Schema) *jsonschema.Schema {
	if s == nil {
		return s
	}
	if _, ok := s.Properties[workbenchIDArg]; !ok && !slices.Contains(s.Required, workbenchIDArg) {
		return s
	}
	c := *s
	c.Properties = maps.Clone(s.Properties)
	delete(c.Properties, workbenchIDArg)
	c.Required = slices.DeleteFunc(slices.Clone(s.Required), func(n string) bool { return n == workbenchIDArg })
	if len(c.Required) == 0 {
		c.Required = nil
	}
	return &c
}

// splitWorkbenchArg takes workbench_id out of args: its value (0 when
// absent) and the args without it — args unchanged when it is absent.
func splitWorkbenchArg(args json.RawMessage) (int64, json.RawMessage, error) {
	if len(bytes.TrimSpace(args)) == 0 || string(bytes.TrimSpace(args)) == "null" {
		return 0, args, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(args, &m); err != nil {
		return 0, nil, &ValidationError{Msg: "arguments must be a JSON object"}
	}
	raw, ok := m[workbenchIDArg]
	if !ok {
		return 0, args, nil
	}
	var id int64
	if err := json.Unmarshal(raw, &id); err != nil || id <= 0 {
		return 0, nil, &ValidationError{Msg: workbenchIDArg + " must be a workbench id (list_workbenches)"}
	}
	delete(m, workbenchIDArg)
	rest, err := json.Marshal(m)
	if err != nil {
		return 0, nil, fmt.Errorf("encoding the arguments: %w", err)
	}
	return id, rest, nil
}

// pinWorkbenchArg returns args with workbench_id set to id: the workbench a
// chat's proposal was resolved to, kept in its stored args.
func pinWorkbenchArg(args json.RawMessage, id int64) (json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(args, &m); err != nil {
		return nil, fmt.Errorf("pinning %s: the arguments are not an object: %w", workbenchIDArg, err)
	}
	if m == nil {
		m = map[string]json.RawMessage{}
	}
	m[workbenchIDArg] = json.RawMessage(strconv.FormatInt(id, 10))
	out, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("pinning %s: %w", workbenchIDArg, err)
	}
	return out, nil
}
