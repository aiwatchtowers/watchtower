package sessionagent

import "watchtower/internal/harness"

// Event is a workbench hook's input in one shape; the type lives in
// internal/harness. This alias stays until the Claude module (plan
// 2026-12-13-harness-modules-phase0, Task 3) moves the last adapter out.
type Event = harness.Event

// BackgroundTask and BackgroundTasks are Event's background_tasks
// (harness.BackgroundTasks).
type (
	BackgroundTask  = harness.BackgroundTask
	BackgroundTasks = harness.BackgroundTasks
)

// decodeEvent decodes one hook input (harness.DecodeEvent).
func decodeEvent(raw []byte) (Event, error) { return harness.DecodeEvent(raw) }
