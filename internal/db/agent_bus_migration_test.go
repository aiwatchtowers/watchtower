package db

import (
	"database/sql"
	"testing"
)

// TestMigration00232_BackfillsDelivererNotices replays goose to 00231, seeds a
// child's start failure (child -> parent) and a deliverer notice (receiver ->
// sender) among the queued rows, applies 00232 and checks that only the
// notice is flagged.
func TestMigration00232_BackfillsDelivererNotices(t *testing.T) {
	t.Parallel()
	raw, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	if err := gooseUpTo(raw, "migrations", 231); err != nil {
		t.Fatalf("migrate to v231: %v", err)
	}
	for _, q := range []string{
		`INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', '/tmp/acme')`,
		`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path, claude_session_id) VALUES (1, 1, 'claude', 'parent', '/tmp/acme', 's1')`,
		`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path, claude_session_id, parent_session_id) VALUES (2, 1, 'claude', 'child', '/tmp/acme', 's2', 1)`,
		`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path, claude_session_id) VALUES (3, 1, 'claude', 'peer', '/tmp/acme', 's3')`,
		// id 1: a child's start failure, child -> parent; id 2: a deliverer notice, peer -> sender;
		// id 3: a failure already delivered; id 4: a finish line.
		`INSERT INTO session_messages (id, workbench_id, from_session_id, to_session_id, kind, text) VALUES (1, 1, 2, 1, 'failure', 'start failed')`,
		`INSERT INTO session_messages (id, workbench_id, from_session_id, to_session_id, kind, text) VALUES (2, 1, 3, 2, 'failure', 'not delivered')`,
		`INSERT INTO session_messages (id, workbench_id, from_session_id, to_session_id, kind, text, state) VALUES (3, 1, 3, 2, 'failure', 'old', 'delivered')`,
		`INSERT INTO session_messages (id, workbench_id, from_session_id, to_session_id, kind, text) VALUES (4, 1, 2, 1, 'finished', 'done')`,
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	if err := gooseUpTo(raw, "migrations", 232); err != nil {
		t.Fatalf("apply 00232: %v", err)
	}
	want := map[int64]int{1: 0, 2: 1, 3: 0, 4: 0}
	for id, w := range want {
		var got int
		if err := raw.QueryRow(`SELECT notice FROM session_messages WHERE id = ?`, id).Scan(&got); err != nil {
			t.Fatalf("read %d: %v", id, err)
		}
		if got != w {
			t.Errorf("message %d: notice = %d, want %d", id, got, w)
		}
	}
}
