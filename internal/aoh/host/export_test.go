package host

// SetAfterPull sets the hook run between the pull and the apply: an error
// from it stands for a process that died there.
func SetAfterPull(h *Host, f func() error) { h.afterPull = f }

// SetBeforeVoid sets the hook run first in the void pass.
func SetBeforeVoid(h *Host, f func() error) { h.beforeVoid = f }

// SetSyncDir sets the runner state file's directory sync, run by every
// save after the rename and before the save returns.
func SetSyncDir(h *Host, f func(dir string) error) { h.file.syncDir = f }

// SetMaxShipRounds sets the per-tick Pack/Ship rounds for a test.
func SetMaxShipRounds(t interface{ Cleanup(func()) }, n int) {
	old := maxShipRounds
	maxShipRounds = n
	t.Cleanup(func() { maxShipRounds = old })
}
