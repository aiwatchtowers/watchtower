package db

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/pressly/goose/v3"
)

// MigrateDownToForTest takes d's main run down to version, rolling the
// always-on hub's run back first (aohDownAll), under gooseMu — for tests
// outside this package that build an old-schema file. Outside a test binary
// it refuses (testing.Testing).
func MigrateDownToForTest(d *DB, version int64) error {
	if !testing.Testing() {
		return errors.New("db.MigrateDownToForTest called outside a test binary")
	}
	gooseMu.Lock()
	defer gooseMu.Unlock()
	if err := d.aohDownAll(context.Background()); err != nil {
		return err
	}
	if err := goose.DownTo(d.DB, "migrations", version); err != nil {
		return fmt.Errorf("migrating down to %d: %w", version, err)
	}
	return nil
}
