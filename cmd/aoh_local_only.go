package cmd

import "watchtower/internal/hub"

// hostTooOldForLocalOnly is shown on both hosts' status and after a change of
// the setting. A warning and no refusal: without the switch this Mac would send
// the text too.
const hostTooOldForLocalOnly = "Your always-on host needs an update. Until then it can send this text to Claude or Codex."

// localOnlyHostWarning is hostTooOldForLocalOnly while a source is kept on this
// Mac, or the setting cannot be read, and the linked always-on host's last
// report comes from a build that does not know the setting. "" also while that
// host has not reported yet, and when the link or the report cannot be read:
// `aoh status` tells about those.
func localOnlyHostWarning() string {
	dir, err := hubDir()
	if err != nil {
		return ""
	}
	s, ok, err := hub.ReadLinkedAOHStatus(dir)
	if err != nil || !ok || !s.PeerIgnoresLocalOnly || len(tickedSources(currentLocalOnly())) == 0 {
		return ""
	}
	return hostTooOldForLocalOnly
}
