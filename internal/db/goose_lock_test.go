package db

import (
	"context"
	"database/sql"

	"github.com/pressly/goose/v3"
)

// Tests drive goose directly through these wrappers: each goose call relinks
// the global registry's Go migrations, so it takes gooseMu like migrate does
// (parallel tests otherwise race under -race).
//
// The always-on hub's run (aoh_migrations.go) sits on top of main's, as
// migrate applies it: a wrapper that rolls main back first rolls the AOH run
// back to nothing, and gooseUp (main to its head) applies the AOH run after
// it. A main Down under the AOH columns would otherwise rebuild a table
// without them.

func gooseUp(db *sql.DB, dir string) error {
	gooseMu.Lock()
	defer gooseMu.Unlock()
	if err := goose.Up(db, dir); err != nil {
		return err
	}
	return (&DB{DB: db}).migrateAOH(context.Background())
}

// aohDownAll rolls the AOH run back to nothing (aoh_migrations.go).
func aohDownAll(db *sql.DB) error {
	return (&DB{DB: db}).aohDownAll(context.Background())
}

func gooseUpTo(db *sql.DB, dir string, version int64) error {
	gooseMu.Lock()
	defer gooseMu.Unlock()
	return goose.UpTo(db, dir, version)
}

func gooseUpByOne(db *sql.DB, dir string) error {
	gooseMu.Lock()
	defer gooseMu.Unlock()
	return goose.UpByOne(db, dir)
}

func gooseDown(db *sql.DB, dir string) error {
	gooseMu.Lock()
	defer gooseMu.Unlock()
	if err := aohDownAll(db); err != nil {
		return err
	}
	return goose.Down(db, dir)
}

func gooseDownTo(db *sql.DB, dir string, version int64) error {
	gooseMu.Lock()
	defer gooseMu.Unlock()
	if err := aohDownAll(db); err != nil {
		return err
	}
	return goose.DownTo(db, dir, version)
}
