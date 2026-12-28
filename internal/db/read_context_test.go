package db

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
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
