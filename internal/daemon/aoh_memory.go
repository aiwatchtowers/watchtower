package daemon

import "watchtower/internal/aoh/link"

// memoryOffOnAOH reports why the memory phase does not run on this host:
// it is the always-on host of a workspace link (AOH Task 23: the AOH never
// writes memory; its vault is the primary's copy, moved in by the host
// runner's aoh/memory Applier). A link this host cannot read keeps the
// phase off (fail closed): an AOH whose link broke must not start writing
// a vault the next copy overwrites. "" : the phase runs (no hub dir, no
// link, or the primary).
//
// The link is read on each memory phase (once per cycle); its writers are
// `aoh link`/`aoh accept` and unlink, and the next cycle sees their change.
func (d *Daemon) memoryOffOnAOH() string { return MemoryOffOnAOH(d.aoh.hubDir) }

// MemoryOffOnAOH is memoryOffOnAOH for the hub dir hubDir ("": no hub
// dir, no link); the CLI's vault-writing memory commands refuse on it too.
func MemoryOffOnAOH(hubDir string) string {
	return offOnAOH(hubDir, "this is the always-on host; its vault is the primary's copy")
}

// knowledgeOffOnAOH reports why Knowledge's own work does not run on this
// host: it is the always-on host of a workspace link (AOH spec §2
// non-goals: the knowledge index, the image descriptions and the
// Confluence sync stay on the primary; the AOH's copy of the config may
// still say knowledge.enabled). On it the knowledge-index phase runs as
// with the switch off (the built-in guide and the kb_dirty prune, both
// host-local), and the media and Confluence phases do not start. A link
// this host cannot read keeps them off too (fail closed, as for memory:
// no billable description on a host whose role is unknown). "" : they run
// as configured. Read on each phase, like memoryOffOnAOH.
func (d *Daemon) knowledgeOffOnAOH() string {
	return offOnAOH(d.aoh.hubDir, "this is the always-on host; Knowledge stays on the primary")
}

// offOnAOH is the role check behind memoryOffOnAOH and knowledgeOffOnAOH:
// onAOH on the always-on host, a reason on a link that cannot be read, ""
// otherwise.
func offOnAOH(hubDir, onAOH string) string {
	if hubDir == "" {
		return ""
	}
	// The role only: link.Open also wants the key store, whose trouble
	// on the primary must not stop its memory pipeline.
	st, linked, err := link.Load(hubDir)
	switch {
	case err == nil && !linked:
		return ""
	case err != nil:
		return "the workspace link cannot be read (" + err.Error() + ")"
	case st.Role == link.RoleAOH:
		return onAOH
	}
	return ""
}
