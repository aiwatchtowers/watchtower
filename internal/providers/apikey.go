package providers

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"watchtower/internal/config"
	"watchtower/internal/fsutil"
)

// apiKeyEnvs maps a provider id to the child environment variable its CLI
// reads an API key from (always-on hub spec §5.1, `aoh llm set-key`). The
// claude CLI prefers ANTHROPIC_API_KEY over the owner's login
// (claude.LoginOverride); codex exec reads CODEX_API_KEY. A provider absent
// here takes no API key.
var apiKeyEnvs = map[string]string{
	"claude": "ANTHROPIC_API_KEY",
	"codex":  "CODEX_API_KEY",
}

// maxAPIKeyBytes bounds a key file: a provider key is well under 1 KiB, so a
// bigger file is not a key.
const maxAPIKeyBytes = 4096

var (
	// ErrNoAPIKeyProvider: the provider is unknown or takes no API key.
	ErrNoAPIKeyProvider = errors.New("this provider takes no API key")
	// ErrBadAPIKey: the key is empty, too long, or carries whitespace or
	// control characters inside it.
	ErrBadAPIKey = errors.New("the key is empty or malformed (one line, no spaces)")
)

// Key problem classes LoadAPIKeys reports. They never carry the key.
const (
	KeyUnreadable = "unreadable"
	KeyWrongMode  = "wrong_mode"
	KeyMalformed  = "malformed"
)

// KeyProblem is a key file LoadAPIKeys did not use, by provider and class.
type KeyProblem struct {
	Provider string
	Class    string
}

func (p KeyProblem) String() string { return p.Provider + ": " + p.Class }

// APIKeyEnv names the child environment variable the provider's API key goes
// into; ok is false for a provider that takes no key.
func APIKeyEnv(provider string) (env string, ok bool) {
	env, ok = apiKeyEnvs[provider]
	return env, ok
}

// APIKeyDir is the folder of the stored key files, <data root>/.aoh/llm.
func APIKeyDir() (string, error) {
	root, err := config.DataRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, ".aoh", "llm"), nil
}

// ChildAPIKeyEnv is the KEY=VALUE entry a provider child's environment
// appends (after the inherited variables, so the stored key wins over a
// stale exported one) when the owner stored a key for provider with
// `aoh llm set-key`; nil when there is none or the file is refused
// (LoadAPIKeys names why; the child keeps the sign-in). It reads the file at
// every spawn, so a rotated key takes effect on the next run without a
// restart, and only provider children get it: the key never goes into the
// process environment other children inherit.
func ChildAPIKeyEnv(provider string) []string {
	name, ok := apiKeyEnvs[provider]
	if !ok {
		return nil
	}
	dir, err := APIKeyDir()
	if err != nil {
		return nil
	}
	key, class := readKeyFile(APIKeyPath(dir, provider))
	if class != "" || key == nil {
		return nil
	}
	return []string{name + "=" + string(key)}
}

// APIKeyPath is the provider's key file in dir (<provider>.key).
func APIKeyPath(dir, provider string) string { return filepath.Join(dir, provider+".key") }

// WriteAPIKey stores key (surrounding whitespace trimmed) as the provider's
// key file in dir: dir is created 0700, the file is written atomically with
// mode 0600, so a crash leaves the old key or the new one, never a torn
// file, and of two concurrent writers the later rename wins. A refused key
// writes nothing.
func WriteAPIKey(dir, provider string, key []byte) error {
	if _, ok := APIKeyEnv(provider); !ok {
		return ErrNoAPIKeyProvider
	}
	key, ok := cleanKey(key)
	if !ok {
		return ErrBadAPIKey
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating the key folder: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("securing the key folder: %w", err)
	}
	return fsutil.WriteFileAtomic(APIKeyPath(dir, provider), key, 0o600)
}

// LoadAPIKeys reads the key files in dir and returns them as KEY=VALUE child
// environment entries, in provider id order. A missing dir or file is no
// problem (the child keeps the login). A file that is unreadable, not a
// regular file, readable by group or others (refused: the owner is told to
// chmod 600), or not a well-formed key is skipped and named in problems by
// class only.
func LoadAPIKeys(dir string) (env []string, problems []KeyProblem) {
	providers := make([]string, 0, len(apiKeyEnvs))
	for p := range apiKeyEnvs {
		providers = append(providers, p)
	}
	slices.Sort(providers)
	for _, p := range providers {
		key, class := readKeyFile(APIKeyPath(dir, p))
		switch {
		case class != "":
			problems = append(problems, KeyProblem{Provider: p, Class: class})
		case key != nil:
			env = append(env, apiKeyEnvs[p]+"="+string(key))
		}
	}
	return env, problems
}

// HasAPIKey says whether provider's key file in dir holds a key that
// LoadAPIKeys would load; class names why a present file would be skipped
// ("" otherwise). It reads only that provider's file and keeps no key.
func HasAPIKey(dir, provider string) (has bool, class string) {
	if _, ok := apiKeyEnvs[provider]; !ok || dir == "" {
		return false, ""
	}
	key, class := readKeyFile(APIKeyPath(dir, provider))
	clear(key)
	return key != nil && class == "", class
}

// readKeyFile returns the key, nil and no class for an absent file, or the
// problem class.
func readKeyFile(path string) ([]byte, string) {
	// O_NONBLOCK: opening a FIFO with no writer would block the caller (the
	// daemon's start, a provider spawn) forever. O_NOFOLLOW: no symlink. The
	// type and mode are checked on the opened file, so a set-key renaming a
	// new file in meanwhile gives the old key or the new one, never a refusal.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ""
	}
	if err != nil {
		return nil, KeyUnreadable
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil, KeyUnreadable
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return nil, KeyWrongMode
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxAPIKeyBytes+1))
	if err != nil {
		return nil, KeyUnreadable
	}
	key, ok := cleanKey(raw)
	if !ok {
		return nil, KeyMalformed
	}
	return key, ""
}

// cleanKey trims surrounding whitespace and accepts one printable ASCII
// token of at most maxAPIKeyBytes.
func cleanKey(raw []byte) ([]byte, bool) {
	if len(raw) > maxAPIKeyBytes {
		return nil, false
	}
	key := bytes.TrimSpace(raw)
	if len(key) == 0 {
		return nil, false
	}
	for _, c := range key {
		if c <= ' ' || c >= 0x7f {
			return nil, false
		}
	}
	return key, true
}
