// Package config carries the primary's settings to the always-on host in
// the peer zone's `config` record (spec §6.3 "Settings", plan Task 22).
//
// The primary (the Mac, or whichever host holds the primary role) is its
// only writer: each tick it reads its settings — the allow-listed keys of
// config.yaml as the owner wrote them, the rows of every Config-class table,
// the personal recipe files and the accounts the owner removed — and saves
// the record when they changed or the workspace key's epoch moved (the
// spec's re-encryption of long-lived records). The AOH only reads it: when
// the record differs from the one it applied last, it marks it in progress
// and applies it in steps that are each atomic (recipe files by rename,
// config.yaml under its write lock, account removals one by one, then every
// table in one BEGIN IMMEDIATE transaction) and records the applied hash
// last, so a crash part-way re-applies the whole record on the next tick.
// A change the daemon reads only at start (config.yaml, a built-in's
// recipe, a removed account) asks the daemon to restart.
//
// The record never holds a credential: no Slack token (workspaces.*), no
// OAuth client, no key, no background-AI answer (P8: consent is given on
// the AOH itself), and none of the host-local settings (paths, hub, db,
// privacy, the workbench).
package config

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"watchtower/internal/aoh/journal"
	wtconfig "watchtower/internal/config"
	"watchtower/internal/hub/secure"
)

// Format is the record's format; an AOH refuses a record of another one.
const Format = 1

// MaxPlainBytes caps the compressed record before sealing: what SealPeer
// takes (its envelope cap less its overhead), so a record that passes here
// is never refused by the sealer.
const MaxPlainBytes = secure.MaxEnvelopeBytes - secure.PeerOverhead

// maxInflatedBytes caps what a record may inflate to on the AOH.
const maxInflatedBytes = 64 << 20

// ErrRecordTooLarge says the primary's settings do not fit one record. The
// publisher logs it and keeps the last record in the zone.
var ErrRecordTooLarge = errors.New("aoh config: the settings do not fit the config record")

// Record is the `config` record's plain text (gzip of its JSON).
type Record struct {
	Format int `json:"format"`
	// Keys maps each RecordKeyPaths entry config.yaml sets to the YAML
	// text of its value; an absent path is unset on the AOH.
	Keys map[string]string `json:"keys"`
	// LocalOnly is On This Mac Only (ai.local_only); nil when the switch was
	// never used on the primary, and then the AOH keeps what it has. It is no
	// key: it has a value for "cannot be read", so nothing else in the record
	// waits for it, and an AOH of a build that does not know it skips the
	// field where it would refuse the key.
	LocalOnly *wtconfig.LocalOnlyCopy `json:"local_only,omitempty"`
	// Tables holds every Config-class table's rows, column → value, in
	// natural-key order. prompts holds only the customised prompts;
	// inbox_folder_routes names its automation by built-in id or, for an
	// owner recipe, slug (RouteBuiltinColumn, RouteSlugColumn) since
	// automation ids are per host.
	Tables map[string][]map[string]any `json:"tables"`
	// Accounts is the directory of the accounts the rows name: the
	// primary's id, its workspace account key (empty while the account is
	// not verified there), Gone when it was removed there.
	Accounts []journal.BatchAccount `json:"accounts"`
	// Recipes maps a recipe file's path under <workspace>/automations
	// ("<slug>.md" or ".builtin/<id>.md") to its content.
	Recipes map[string]string `json:"recipes"`
	// Removed lists the accounts the owner removed on the primary.
	Removed []RemovedAccount `json:"removed"`
}

// RemovedAccount is an account the owner removed on the primary, by its
// workspace account key.
type RemovedAccount struct {
	Source string `json:"source"`
	Key    string `json:"key"`
}

// RouteBuiltinColumn and RouteSlugColumn replace
// inbox_folder_routes.automation_id in the record: the automation's
// builtin_id (NULL for an owner recipe) and slug, the "@automation_key"
// the journal uses (a built-in and an owner recipe may share a slug).
const (
	RouteBuiltinColumn = "automation_builtin_id"
	RouteSlugColumn    = "automation_slug"
)

// RecordKeyPaths are the config.yaml paths the record carries, each a
// value or a whole section. What is left out stays per host: the
// workspaces and their Slack tokens, active_workspace, the hub, db,
// privacy, transcripts, workbench and mac_load sections, the CLI paths, the
// Ollama URL, the chat's claude.ai switches, the sync loop's own cadence, the
// Jira site binding, and the legacy features.* block. ai.local_only has a
// field of its own: Record.LocalOnly.
var RecordKeyPaths = []string{
	"ai.provider", "ai.model", "ai.models", "ai.providers", "ai.fallback", "ai.context_budget", "ai.workers",
	"sync.initial_history_days", "sync.backfill_days", "sync.sync_threads",
	"digest", "briefing", "inbox", "knowledge", "ideas", "streams", "reaction_commands", "plan_usage",
	"approval_cards", "tracks", "people", "calendar", "gmail", "imap", "linear", "day_plan", "memory",
	"targets", "catchup",
	"jira.enabled", "jira.sync_interval_mins", "jira.features", "jira.changelog_issues_per_sync",
}

// configTables are the Config-class tables, sorted.
func configTables() []string {
	var out []string
	for name, spec := range journal.Tables {
		if spec.Class == journal.Config {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// encode is the record's plain text and its hash (over the JSON, so the
// gzip's own bytes never decide it). Go's JSON sorts map keys, so the same
// settings always hash the same.
func encode(r Record) (plain []byte, sum string, err error) {
	raw, err := json.Marshal(r)
	if err != nil {
		return nil, "", fmt.Errorf("aoh config: encoding the record: %w", err)
	}
	if len(raw) > maxInflatedBytes {
		// The AOH would refuse it on decode: never replace the last good one.
		return nil, "", fmt.Errorf("%w (%d bytes of JSON, cap %d)", ErrRecordTooLarge, len(raw), maxInflatedBytes)
	}
	h := sha256.Sum256(raw)
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		return nil, "", fmt.Errorf("aoh config: compressing the record: %w", err)
	}
	if err := zw.Close(); err != nil {
		return nil, "", fmt.Errorf("aoh config: compressing the record: %w", err)
	}
	if buf.Len() > MaxPlainBytes {
		return nil, "", fmt.Errorf("%w (%d bytes compressed, cap %d)", ErrRecordTooLarge, buf.Len(), MaxPlainBytes)
	}
	return buf.Bytes(), hex.EncodeToString(h[:]), nil
}

// decode reads a record's plain text: numbers stay json.Number.
func decode(plain []byte) (Record, string, error) {
	zr, err := gzip.NewReader(bytes.NewReader(plain))
	if err != nil {
		return Record{}, "", fmt.Errorf("aoh config: reading the record: %w", err)
	}
	raw, err := io.ReadAll(io.LimitReader(zr, maxInflatedBytes+1))
	if err != nil {
		return Record{}, "", fmt.Errorf("aoh config: reading the record: %w", err)
	}
	if len(raw) > maxInflatedBytes {
		return Record{}, "", errors.New("aoh config: the record inflates past its cap")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var r Record
	if err := d.Decode(&r); err != nil {
		return Record{}, "", fmt.Errorf("aoh config: decoding the record: %w", err)
	}
	if r.Format != Format {
		return Record{}, "", fmt.Errorf("aoh config: record format %d, this host reads %d", r.Format, Format)
	}
	h := sha256.Sum256(raw)
	return r, hex.EncodeToString(h[:]), nil
}
