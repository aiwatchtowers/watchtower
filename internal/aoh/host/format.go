package host

// Format checks (spec §5). The lease carries the format of its last
// writer: a take refuses a newer one (lease.ErrFormatNewer, status
// format_mismatch), and the primary does not ask a newer holder for the
// lease (requestHandback). A pulled batch of a newer format is not applied
// and stops the gated phases (pullApply sets formatBlocked; HeldNow is
// false while it waits). Here: the peer's applied record of another
// format, which is shown on both hosts and gates nothing.

// checkPeerFormat reports format_mismatch when the peer's applied record
// carries a format other than this build's.
func (h *Host) checkPeerFormat(r *tickResult) {
	if h.peerRec != nil && h.peerRec.Format != 0 && h.peerRec.Format != h.format {
		r.reason(ReasonFormatMismatch)
	}
}
