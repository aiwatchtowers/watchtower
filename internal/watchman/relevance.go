package watchman

// The relevance check's data (spec 2026-12-01-watchman-autofinish §3): what
// one light-tier call is shown about an open leaf of an armed target, and its
// reply. Data only — the check runs and acts in internal/watchmanact
// (WATCHMAN-06).

// The relevance verdicts.
const (
	RelevanceCurrent     = "current"
	RelevanceDoneAlready = "done_already"
	RelevanceObsolete    = "obsolete"
)

// RelevanceInput is one leaf as the model sees it: its title and intent, the
// plan task text when the intent names a plan file and task, main's log
// since the leaf was created (over the paths the task names), and the titles
// of its done siblings.
type RelevanceInput struct {
	Title, Intent, PlanTask, Log string
	DoneSiblings                 []string
}

// RelevanceVerdict is the model's reply: current, done_already or obsolete,
// a one-line reason, and the commits (hashes from the log) it rests on.
type RelevanceVerdict struct {
	Verdict, Reason string
	Commits         []string
}
