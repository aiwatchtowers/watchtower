package db

// EnsureWorkspaceRowSQL is ensureWorkspaceRowSQL for the always-on hub's
// journal, which merges a shipped workspace projection onto this host's
// row in its own apply transaction (journal.ProjectCursors): on a host
// whose Inbox has not run yet there is no row, and the UPDATE would drop
// the watermark. The same statement as every other writer's, so a host's
// own first writer and an apply racing on an empty table leave one row.
const EnsureWorkspaceRowSQL = ensureWorkspaceRowSQL
