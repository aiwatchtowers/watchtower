package config

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
)

var (
	errLocalOnlyNotSaid = errors.New("the config file does not say whether it is on")
	// "sources: []" is nothing ticked; no list at all is a damaged file.
	errLocalOnlyNoSources = errors.New("the config file says it is on and names no sources")
)

// ReadLocalOnly reads the AI settings for On This Mac Only from the config
// file as it is now. Everything is judged by one read of the file. An error
// means that nothing says whether raw text may leave this Mac. wasOn: the
// caller knows that the switch was on (LocalOnlyMarked), so a file that does
// not say otherwise is an error too. said: the file says on or off.
func ReadLocalOnly(path string, wasOn bool) (ai AIConfig, said bool, err error) {
	if _, held := localOnlyNotWritten.Load(writeLockKey(path)); held {
		return AIConfig{}, false, errLocalOnlyNotWritten
	}
	return readLocalOnly(path, wasOn)
}

func readLocalOnly(path string, wasOn bool) (ai AIConfig, said bool, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if !wasOn && errors.Is(err, fs.ErrNotExist) {
			return AIConfig{}, false, nil // no config file: the switch was never on
		}
		return AIConfig{}, false, err
	}
	cfg, err := LoadBytes(raw)
	if err != nil {
		if !wasOn && !bytes.Contains(bytes.ToLower(raw), []byte("local_only")) {
			return AIConfig{}, false, nil // broken elsewhere: this feature holds nothing up
		}
		return AIConfig{}, false, err
	}
	enabled, sources := LocalOnlySpelled(raw)
	switch {
	case wasOn && !enabled:
		return AIConfig{}, false, errLocalOnlyNotSaid
	case cfg.AI.LocalOnly.Enabled && !sources:
		return AIConfig{}, false, errLocalOnlyNoSources
	}
	// A failure holds nothing up but the choice to send, which needs InFile.
	if inFile, err := AIRoutingInFile(raw); err == nil {
		cfg.AI.InFile = &inFile
	}
	return cfg.AI, enabled, nil
}
