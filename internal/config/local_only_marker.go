package config

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"syscall"
)

// The marker says that On This Mac Only was turned on and not turned off
// again: an empty file beside config.yaml. With it a file that lost
// ai.local_only, or is lost itself, does not read as the switch being off, also
// in a process that never saw it on. It is written and removed only under the
// config's write lock. The Desktop's LocalOnlyMarker is the same.

// ErrLocalOnlyMarker is a marker that could not be written.
var ErrLocalOnlyMarker = errors.New("writing the On This Mac Only marker")

// localOnlyMarker is the marker's path for the config file at configPath.
func localOnlyMarker(configPath string) string { return configPath + ".local-only" }

// LocalOnlyMarked reports whether the marker is there. One that cannot be
// looked at counts as there.
func LocalOnlyMarked(configPath string) bool {
	_, err := os.Lstat(localOnlyMarker(configPath))
	return err == nil || !errors.Is(err, fs.ErrNotExist)
}

// KeepLocalOnlyMarker writes a missing marker, for a reader that found the
// switch on. The reader may be late by an off, so the file is read again under
// the write lock and has to say on still. While somebody else holds the lock
// nothing happens: the next read tries again.
func KeepLocalOnlyMarker(configPath string) error {
	if LocalOnlyMarked(configPath) {
		return nil
	}
	// Not WithWriteLock: it would wait, and a writer in this process would
	// fail meanwhile with ErrWriteLockHeld.
	f, err := os.OpenFile(configPath+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // the folder is gone, and the switch with it
	} else if err != nil {
		return fmt.Errorf("%w: %w", ErrLocalOnlyMarker, err)
	}
	defer f.Close()
	if err := flockRetry(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); errors.Is(err, syscall.EWOULDBLOCK) {
		return nil
	} else if err != nil {
		return fmt.Errorf("%w: %w", ErrLocalOnlyMarker, err)
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return nil // it does not say on any more
	}
	if c, _, _ := SalvageLocalOnly(raw); !c.Enabled {
		return nil
	}
	return createLocalOnlyMarker(localOnlyMarker(configPath))
}

func createLocalOnlyMarker(marker string) error {
	f, err := os.OpenFile(marker, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrLocalOnlyMarker, err)
	}
	return f.Close()
}

// withLocalOnlyMarker runs write, which puts next in place of the config file,
// and keeps the marker in step: on = the marker first, off = the marker last.
// next that says neither leaves it alone. The caller holds the write lock.
func withLocalOnlyMarker(configPath string, next []byte, write func() error) error {
	c, said, _ := SalvageLocalOnly(next)
	marked := LocalOnlyMarked(configPath)
	if said && c.Enabled && !marked {
		if err := createLocalOnlyMarker(localOnlyMarker(configPath)); err != nil {
			return err
		}
	}
	if err := write(); err != nil {
		if !marked {
			_ = os.Remove(localOnlyMarker(configPath))
		}
		return err
	}
	if said && !c.Enabled {
		// The settings are saved and say off. A marker that stays only holds
		// the data back should they get lost.
		if err := os.Remove(localOnlyMarker(configPath)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("removing the On This Mac Only marker: %v", err)
		}
	}
	return nil
}
