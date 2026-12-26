package cmd

import (
	"fmt"

	"watchtower/internal/daemon"
)

// aohMemoryRefusal refuses a memory command that writes the vault
// (consolidate, seed, reset-to, migrate-slack-ids) on the always-on host of
// a workspace link, and on a host whose link does not read, as the daemon
// keeps its memory phase off there (AOH Task 23): the AOH's vault is the
// primary's copy, and a change made there is not shipped back; the next
// full copy drops it. Read-only commands and the index rebuilds stay open.
// nil without a hub dir or a link.
func aohMemoryRefusal() error {
	dir, err := hubDir()
	if err != nil {
		return nil //nolint:nilerr // no hub dir, no link: the command is not ours to refuse
	}
	if why := daemon.MemoryOffOnAOH(dir); why != "" {
		return fmt.Errorf("refused: %s — memory is written on the primary; nothing was written", why)
	}
	return nil
}
