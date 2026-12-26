// Package dbkeytest holds in-memory dbkey.Keychain fakes for tests: no test
// ever reaches the real Keychain.
package dbkeytest

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"sync"

	"watchtower/internal/dbkey"
)

// errSecDuplicateItem and errSecDecode, as the real Keychain reports them.
const (
	statusDuplicateItem int32 = -25299
	statusDecode        int32 = -26275
)

// blobMagic starts every fake-wrapped blob.
var blobMagic = []byte("fakewrap")

// FakeKeychain is an in-memory Keychain with one access group. It records
// every call as "Op" or "Op:<tag or account>" and can fail any op. Wrap is a
// reversible transform keyed by the SE key (no crypto): a blob opens only
// with the SE key that wrapped it.
type FakeKeychain struct {
	mu       sync.Mutex
	group    string
	nextSE   uint64
	seKeys   map[string]uint64 // tag -> SE key serial
	items    map[string][]byte // account -> blob
	failNext map[string]error
	fail     map[string]error
	calls    []string
	// path, when set, holds nextSE, seKeys and items as JSON, read before
	// and written after every call (NewFileFakeKeychain).
	path string
}

// fileState is a file-backed fake's state on disk.
type fileState struct {
	NextSE uint64            `json:"next_se"`
	SEKeys map[string]uint64 `json:"se_keys"`
	Items  map[string][]byte `json:"items"`
}

// NewFileFakeKeychain is NewFakeKeychain with its SE keys and items kept in
// the JSON file at path, so several processes share one Keychain. It does no
// locking of its own: callers serialize through their own lock (dbkey.lock).
// Calls and injected failures stay per process.
func NewFileFakeKeychain(path, group string) *FakeKeychain {
	f := NewFakeKeychain(group)
	f.path = path
	return f
}

// load reads the file-backed state; a missing file is an empty Keychain.
// The caller holds f.mu.
func (f *FakeKeychain) load() error {
	if f.path == "" {
		return nil
	}
	data, err := os.ReadFile(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		f.nextSE, f.seKeys, f.items = 0, map[string]uint64{}, map[string][]byte{}
		return nil
	}
	if err != nil {
		return fmt.Errorf("dbkeytest: read %s: %w", f.path, err)
	}
	var st fileState
	if err := json.Unmarshal(data, &st); err != nil {
		return fmt.Errorf("dbkeytest: parse %s: %w", f.path, err)
	}
	f.nextSE, f.seKeys, f.items = st.NextSE, st.SEKeys, st.Items
	if f.seKeys == nil {
		f.seKeys = map[string]uint64{}
	}
	if f.items == nil {
		f.items = map[string][]byte{}
	}
	return nil
}

// save writes the file-backed state through a temporary file and a rename.
// The caller holds f.mu.
func (f *FakeKeychain) save() error {
	if f.path == "" {
		return nil
	}
	data, err := json.Marshal(fileState{NextSE: f.nextSE, SEKeys: f.seKeys, Items: f.items})
	if err != nil {
		return err
	}
	tmp := f.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("dbkeytest: write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, f.path); err != nil {
		return fmt.Errorf("dbkeytest: rename %s: %w", tmp, err)
	}
	return nil
}

// SECreated is how many SE keys this Keychain ever created (across
// processes for a file-backed fake).
func (f *FakeKeychain) SECreated() (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.load(); err != nil {
		return 0, err
	}
	return f.nextSE, nil
}

// NewFakeKeychain returns an empty fake whose AccessGroup is group.
func NewFakeKeychain(group string) *FakeKeychain {
	return &FakeKeychain{
		group:    group,
		seKeys:   map[string]uint64{},
		items:    map[string][]byte{},
		failNext: map[string]error{},
		fail:     map[string]error{},
	}
}

// FailNext makes the next call to op (a method name) return err.
func (f *FakeKeychain) FailNext(op string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failNext[op] = err
}

// Fail makes every call to op return err.
func (f *FakeKeychain) Fail(op string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[op] = err
}

// Calls returns the calls so far, in order.
func (f *FakeKeychain) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// Wipe drops every SE key and item: a new Mac.
func (f *FakeKeychain) Wipe() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.load(); err != nil {
		panic(err)
	}
	f.seKeys = map[string]uint64{}
	f.items = map[string][]byte{}
	if err := f.save(); err != nil {
		panic(err)
	}
}

// begin records a call and returns its injected failure, if any. The caller
// holds f.mu.
func (f *FakeKeychain) begin(op, arg string) error {
	if arg != "" {
		f.calls = append(f.calls, op+":"+arg)
	} else {
		f.calls = append(f.calls, op)
	}
	if err, ok := f.failNext[op]; ok {
		delete(f.failNext, op)
		return err
	}
	if err := f.fail[op]; err != nil {
		return err
	}
	return f.load()
}

// inGroup: items of another group are not visible.
func (f *FakeKeychain) inGroup(group string) error {
	if group != f.group {
		return fmt.Errorf("%w: group %q", dbkey.ErrKeyMissing, group)
	}
	return nil
}

func (f *FakeKeychain) AccessGroup() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("AccessGroup", ""); err != nil {
		return "", err
	}
	return f.group, nil
}

func (f *FakeKeychain) CreateSEKey(group, tag string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("CreateSEKey", tag); err != nil {
		return err
	}
	if group != f.group {
		return &dbkey.OSStatusError{Op: "CreateSEKey", Status: -34018}
	}
	if _, ok := f.seKeys[tag]; ok {
		return &dbkey.OSStatusError{Op: "CreateSEKey", Status: statusDuplicateItem}
	}
	f.nextSE++
	f.seKeys[tag] = f.nextSE
	return f.save()
}

func (f *FakeKeychain) DeleteSEKey(group, tag string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("DeleteSEKey", tag); err != nil {
		return err
	}
	if err := f.inGroup(group); err != nil {
		return err
	}
	if _, ok := f.seKeys[tag]; !ok {
		return fmt.Errorf("%w: SE key %s", dbkey.ErrKeyMissing, tag)
	}
	delete(f.seKeys, tag)
	return f.save()
}

func (f *FakeKeychain) Wrap(group, tag string, plain []byte) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("Wrap", tag); err != nil {
		return nil, err
	}
	serial, err := f.seKey(group, tag)
	if err != nil {
		return nil, err
	}
	blob := slices.Clone(blobMagic)
	blob = binary.BigEndian.AppendUint64(blob, serial)
	return append(blob, transform(plain, tag, serial)...), nil
}

func (f *FakeKeychain) Unwrap(group, tag string, blob []byte) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("Unwrap", tag); err != nil {
		return nil, err
	}
	serial, err := f.seKey(group, tag)
	if err != nil {
		return nil, err
	}
	head := len(blobMagic) + 8
	if len(blob) < head || !bytes.Equal(blob[:len(blobMagic)], blobMagic) ||
		binary.BigEndian.Uint64(blob[len(blobMagic):head]) != serial {
		return nil, fmt.Errorf("%w: %w", dbkey.ErrUnwrapRejected,
			&dbkey.OSStatusError{Op: "Unwrap", Status: statusDecode})
	}
	return transform(blob[head:], tag, serial), nil
}

func (f *FakeKeychain) seKey(group, tag string) (uint64, error) {
	if err := f.inGroup(group); err != nil {
		return 0, err
	}
	serial, ok := f.seKeys[tag]
	if !ok {
		return 0, fmt.Errorf("%w: SE key %s", dbkey.ErrKeyMissing, tag)
	}
	return serial, nil
}

// transform XORs data with a stream drawn from the tag and the SE serial;
// applying it twice gives data back.
func transform(data []byte, tag string, serial uint64) []byte {
	pad := binary.BigEndian.AppendUint64([]byte(tag), serial)
	out := make([]byte, len(data))
	for i, b := range data {
		out[i] = b ^ pad[i%len(pad)] ^ byte(i*31+7)
	}
	return out
}

func (f *FakeKeychain) AddWrapped(group, account string, blob []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("AddWrapped", account); err != nil {
		return err
	}
	if group != f.group {
		return &dbkey.OSStatusError{Op: "AddWrapped", Status: -34018}
	}
	if _, ok := f.items[account]; ok {
		return &dbkey.OSStatusError{Op: "AddWrapped", Status: statusDuplicateItem}
	}
	f.items[account] = slices.Clone(blob)
	return f.save()
}

func (f *FakeKeychain) GetWrapped(group, account string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("GetWrapped", account); err != nil {
		return nil, err
	}
	if err := f.inGroup(group); err != nil {
		return nil, err
	}
	blob, ok := f.items[account]
	if !ok {
		return nil, fmt.Errorf("%w: item %s", dbkey.ErrKeyMissing, account)
	}
	return slices.Clone(blob), nil
}

func (f *FakeKeychain) DeleteWrapped(group, account string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("DeleteWrapped", account); err != nil {
		return err
	}
	if err := f.inGroup(group); err != nil {
		return err
	}
	if _, ok := f.items[account]; !ok {
		return fmt.Errorf("%w: item %s", dbkey.ErrKeyMissing, account)
	}
	delete(f.items, account)
	return f.save()
}

func (f *FakeKeychain) ListWrapped(group string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("ListWrapped", ""); err != nil {
		return nil, err
	}
	if group != f.group {
		return nil, nil
	}
	ids := make([]string, 0, len(f.items))
	for id := range f.items {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids, nil
}

// NoEntitlement is the Keychain of a build without the access group: the dev
// kind on any platform. AccessGroup returns dbkey.ErrNoEntitlement; any other
// method panics, failing the test, because an unentitled build must never
// reach the Keychain.
func NoEntitlement() dbkey.Keychain { return noEntitlement{} }

type noEntitlement struct{}

func (noEntitlement) AccessGroup() (string, error) { return "", dbkey.ErrNoEntitlement }

func (noEntitlement) CreateSEKey(string, string) error { panic(unentitled("CreateSEKey")) }

func (noEntitlement) DeleteSEKey(string, string) error { panic(unentitled("DeleteSEKey")) }

func (noEntitlement) Wrap(string, string, []byte) ([]byte, error) { panic(unentitled("Wrap")) }

func (noEntitlement) Unwrap(string, string, []byte) ([]byte, error) { panic(unentitled("Unwrap")) }

func (noEntitlement) AddWrapped(string, string, []byte) error { panic(unentitled("AddWrapped")) }

func (noEntitlement) GetWrapped(string, string) ([]byte, error) { panic(unentitled("GetWrapped")) }

func (noEntitlement) DeleteWrapped(string, string) error { panic(unentitled("DeleteWrapped")) }

func (noEntitlement) ListWrapped(string) ([]string, error) { panic(unentitled("ListWrapped")) }

func unentitled(op string) string {
	return "dbkeytest: " + op + " reached the Keychain of a build without the entitlement"
}

var (
	_ dbkey.Keychain = (*FakeKeychain)(nil)
	_ dbkey.Keychain = noEntitlement{}
)
