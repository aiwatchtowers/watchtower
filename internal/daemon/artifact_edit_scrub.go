package daemon

import "time"

// phaseArtifactEditScrub drops the edited text of the artifact_edit rows a
// dead process left behind (db.ScrubStrandedArtifactEdits; no status
// changes). It is not lease-gated (AOH-01): it writes only a chat's rows,
// which the hand-back journal keeps on their own host. An error is logged
// and the cycle goes on; the next cycle tries again.
func (d *Daemon) phaseArtifactEditScrub() {
	if d.db == nil {
		return
	}
	if _, err := d.db.ScrubStrandedArtifactEdits(time.Now()); err != nil {
		d.logger.Printf("artifact edit scrub: %v", err)
	}
}
