package sessionagent

import "watchtower/internal/harness"

// Event is a workbench hook's input in one shape; the type lives in
// internal/harness. The alias keeps the adapters' signatures short.
type Event = harness.Event

// BackgroundTask and BackgroundTasks are Event's background_tasks
// (harness.BackgroundTasks).
type (
	BackgroundTask  = harness.BackgroundTask
	BackgroundTasks = harness.BackgroundTasks
)
