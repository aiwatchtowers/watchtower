package db

import "github.com/pressly/goose/v3"

// AOH version 4 (owner ask #2469 (a)): the hand-back tables whose rows both
// hosts insert outside the writer lease — workbench targets, button outputs,
// phaseMemory's pipeline steps — key by (host, origin_id) as the run ledgers
// of version 2 do: host = the writer host's id ('' = this host's own row),
// origin_id = the row's id on its writer host (NULL = local; SQLite never
// counts two NULLs equal, so local rows never collide in the unique index).
//
// A tolerant Go migration for the same reason as version 2: it adds a column
// only when absent and only to a table that exists, so a drifted file still
// opens and a schema.sql repair (the table back with these columns) reopens.

const aohHostOriginVersion = 4

// aohHostOriginFile names version 4 in the drift check's migration list.
const aohHostOriginFile = "aoh_migrations/00004_aoh_host_origin.go"

var aohHostOriginColumns = []aohColumn{
	{"targets", "host", "TEXT NOT NULL DEFAULT ''"},
	{"targets", "origin_id", "INTEGER"},
	{"automation_outputs", "host", "TEXT NOT NULL DEFAULT ''"},
	{"automation_outputs", "origin_id", "INTEGER"},
	{"pipeline_steps", "host", "TEXT NOT NULL DEFAULT ''"},
	{"pipeline_steps", "origin_id", "INTEGER"},
}

var aohHostOriginIndexes = []aohIndex{
	{"targets", "idx_targets_host_origin", "CREATE UNIQUE INDEX IF NOT EXISTS idx_targets_host_origin ON targets(host, origin_id)"},
	{"automation_outputs", "idx_automation_outputs_host_origin", "CREATE UNIQUE INDEX IF NOT EXISTS idx_automation_outputs_host_origin ON automation_outputs(host, origin_id)"},
	{"pipeline_steps", "idx_pipeline_steps_host_origin", "CREATE UNIQUE INDEX IF NOT EXISTS idx_pipeline_steps_host_origin ON pipeline_steps(host, origin_id)"},
}

func aohHostOriginSQL() string { return aohColumnsSQL(aohHostOriginColumns, aohHostOriginIndexes) }

func aohHostOriginMigration() *goose.Migration {
	return aohColumnsMigration(aohHostOriginVersion, aohHostOriginColumns, aohHostOriginIndexes)
}
