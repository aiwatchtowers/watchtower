package claude

import "watchtower/internal/harness"

// SilentReplies implements harness.SilentReplier. A finished background task
// wakes Claude Code's agent, told to end with an empty reply when it has
// nothing to say; the transcript then holds this text, written by the CLI
// (model "<synthetic>") or by the model itself. The model name does not tell
// it: the CLI's API errors are "<synthetic>" too.
func (module) SilentReplies() []string { return []string{"No response requested."} }

var _ harness.SilentReplier = module{}
