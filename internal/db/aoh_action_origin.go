package db

import "github.com/pressly/goose/v3"

// AOH version 9: agent_actions keys by (host, origin_id) as the tables of
// version 4 do. Both hosts insert proposals outside the writer lease (the
// Mac's chat and workbench proposals never ship, the holder's automation
// proposals do), so a shipped action can carry an id the receiver already
// used for a row of its own; keyed by id, apply found that private row and
// skipped the action. host = the writer host's id ('' = this host's own
// row), origin_id = the row's id on its writer host (NULL = local; two
// NULLs never collide in the unique index).
//
// No backfill: every row present when this runs becomes a local row (an
// empty host). A copy an earlier build applied from the peer kept the
// peer's id as its own, so it stays reachable by that id; nothing of the
// feature has been released, so no such copy exists outside development.
//
// A tolerant Go migration for the same reason as versions 2 and 4: it adds
// a column only when absent and only to a table that exists.

const aohActionOriginVersion = 9

// aohActionOriginFile names version 9 in the drift check's migration list.
const aohActionOriginFile = "aoh_migrations/00009_aoh_action_origin.go"

var aohActionOriginColumns = []aohColumn{
	{"agent_actions", "host", "TEXT NOT NULL DEFAULT ''"},
	{"agent_actions", "origin_id", "INTEGER"},
}

var aohActionOriginIndexes = []aohIndex{
	{"agent_actions", "idx_agent_actions_host_origin", "CREATE UNIQUE INDEX IF NOT EXISTS idx_agent_actions_host_origin ON agent_actions(host, origin_id)"},
}

func aohActionOriginSQL() string {
	return aohColumnsSQL(aohActionOriginColumns, aohActionOriginIndexes)
}

func aohActionOriginMigration() *goose.Migration {
	return aohColumnsMigration(aohActionOriginVersion, aohActionOriginColumns, aohActionOriginIndexes)
}
