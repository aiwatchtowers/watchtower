package db

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/dbtest"
)

// The ctx-taking reads behind the session report and the git refresher leave
// the queue of the pool's one connection when their ctx ends.
func TestContextReadsLeaveTheConnectionQueue(t *testing.T) {
	reads := map[string]func(ctx context.Context, d *DB) error{
		"GetWorkbenchBoardContext": func(ctx context.Context, d *DB) error {
			_, err := d.GetWorkbenchBoardContext(ctx, 1)
			return err
		},
		"GetWorkbenchContext": func(ctx context.Context, d *DB) error {
			_, err := d.GetWorkbenchContext(ctx, 1)
			return err
		},
		"SessionLeafOwners": func(ctx context.Context, d *DB) error {
			_, err := d.SessionLeafOwners(ctx, 1)
			return err
		},
		"SessionBindings": func(ctx context.Context, d *DB) error {
			_, err := d.SessionBindings(ctx, 1)
			return err
		},
		"SessionLinkedTargetsContext": func(ctx context.Context, d *DB) error {
			_, err := d.SessionLinkedTargetsContext(ctx, 1)
			return err
		},
		"PRStatesContext": func(ctx context.Context, d *DB) error {
			_, err := d.PRStatesContext(ctx, 1, 1)
			return err
		},
		"ListOwnerAsksContext": func(ctx context.Context, d *DB) error {
			_, err := d.ListOwnerAsksContext(ctx, 1, OwnerAskFilter{})
			return err
		},
		"SessionFolderPath's column check": func(ctx context.Context, d *DB) error {
			_, _, err := d.SessionFolderPath(ctx, 1)
			return err
		},
	}
	for name, read := range reads {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := OpenTestDB(t)
				held, err := d.Conn(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- read(ctx, d) }()
				<-ctx.Done()
				synctest.Wait()
				select {
				case err := <-done:
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Errorf("the read ended with %v, want the ctx's deadline", err)
					}
				default:
					t.Error("the read still waits for the connection after its ctx ended")
				}
				if err := held.Close(); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

// Every statement of the reads that run more than one goes to the driver
// under the caller's ctx: with one behind a call that takes none, a run cut
// between two statements would queue for the connection again.
func TestContextReadsRunEveryStatementUnderTheirContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watchtower.db")
	seed, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	wb, err := seed.CreateWorkbench("acme", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The stored columns are read only on a board that defines some.
	if _, err := seed.ReplaceBoardColumns(wb, BoardColumns{Columns: []BoardColumn{{Status: "todo", Title: "Next"}}}); err != nil {
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}

	reads := map[string]struct {
		read func(ctx context.Context, d *DB) error
		want []string // a part of each statement, in order
	}{
		"GetWorkbenchBoardContext": {
			func(ctx context.Context, d *DB) error { _, err := d.GetWorkbenchBoardContext(ctx, wb); return err },
			[]string{"FROM targets", "FROM project_comments", "FROM target_status_history", "FROM workbench_target_archive",
				"FROM workbench_board_columns", "JOIN workbench_board_columns"},
		},
		"ListOwnerAsksContext": {
			func(ctx context.Context, d *DB) error {
				_, err := d.ListOwnerAsksContext(ctx, wb, OwnerAskFilter{})
				return err
			},
			[]string{"pragma_table_info", "FROM owner_asks"},
		},
		"SessionFolderPath": {
			func(ctx context.Context, d *DB) error {
				if _, _, err := d.SessionFolderPath(ctx, 1); !errors.Is(err, ErrTerminalSessionNotFound) {
					return err
				}
				return nil
			},
			[]string{"pragma_table_info", "FROM terminal_sessions"},
		},
	}
	type callerKey struct{}
	for name, c := range reads {
		t.Run(name, func(t *testing.T) {
			var got []string
			var seen []context.Context
			d := &DB{DB: dbtest.OpenWatched(t, path, func(ctx context.Context, query string) {
				got = append(got, query)
				seen = append(seen, ctx)
				if ctx.Value(callerKey{}) == nil {
					t.Errorf("a statement ran without the caller's ctx: %s", query)
				}
			})}
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(), callerKey{}, true))
			defer cancel()
			if err := c.read(ctx, d); err != nil {
				t.Fatal(err)
			}
			// A ctx that keeps the caller's values but not its cancel would
			// leave the statement queued after the caller gave up.
			cancel()
			for i, sc := range seen {
				if sc.Err() == nil {
					t.Errorf("statement %d ran under a ctx the caller's cancel does not end", i)
				}
			}
			if len(got) != len(c.want) {
				t.Fatalf("%d statements, want %d:\n%s", len(got), len(c.want), strings.Join(got, "\n"))
			}
			for i, part := range c.want {
				if !strings.Contains(got[i], part) {
					t.Errorf("statement %d is %q, want one with %q", i, got[i], part)
				}
			}
		})
	}
}
