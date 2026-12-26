package claude

import (
	"path/filepath"

	"watchtower/internal/harness"
)

// AnalyticsRoots is the folder Claude Code keeps its transcripts under.
func (module) AnalyticsRoots(e harness.Env) []string {
	return []string{filepath.Join(home(e), "projects")}
}

// AnalyticsReport: the report's texts without a variant are Claude Code's,
// its cache expires by the listed TTLs, and its transcripts carry both the
// compactions and the blocked calls.
func (module) AnalyticsReport() harness.AnalyticsReport {
	return harness.AnalyticsReport{CountsCompactions: true, CountsDenials: true}
}

var _ harness.Analytics = module{}
