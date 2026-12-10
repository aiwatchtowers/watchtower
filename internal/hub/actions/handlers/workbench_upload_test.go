package handlers

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"watchtower/internal/chatstore"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/hubtest"
	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/hub/wire"
)

// pngBytes is the smallest bytes chatstore.ValidateAttachment reads as PNG.
var pngBytes = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 32)...)

const wbUploadID = "8f1c2b3a-0000-4000-8000-0000000000aa"

// wbUploadEnv is an env whose handlers store phone uploads in dir.
func wbUploadEnv(t *testing.T) (*env, string) {
	t.Helper()
	e := newEnv(t)
	dir := filepath.Join(t.TempDir(), "phone_uploads")
	e.h = Register(actions.NewDispatcher(), Deps{DB: e.db, Store: e.store, Sessions: e.port, UploadsDir: dir})
	return e, dir
}

// wbUpload seals plain and returns the intake whose Download writes it.
func wbUpload(t *testing.T, device secure.ID, wb int64, name string, plain []byte) actions.WorkbenchUploadIntake {
	t.Helper()
	sealed, d, err := secure.EncryptAsset(plain, secure.ID{1}, make([]byte, 32), 1024)
	if err != nil {
		t.Fatal(err)
	}
	return actions.WorkbenchUploadIntake{
		Device: device, UploadID: wbUploadID, WorkbenchID: wb, Name: name, Mime: "image/png",
		Size: int64(len(plain)), Descriptor: &d,
		Download: func(_ context.Context, dst string) error { return os.WriteFile(dst, sealed, 0o600) },
	}
}

func dirFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestWorkbenchUploadStoresAnImage(t *testing.T) {
	e, dir := wbUploadEnv(t)
	out := e.h.IntakeWorkbenchUpload(context.Background(), wbUpload(t, e.device, e.workbench(), "shot.png", pngBytes))
	wantOutcome(t, out, wire.StatusApplied, "")
	if out.Result["upload_id"] != wbUploadID {
		t.Fatalf("result %v", out.Result)
	}
	path := filepath.Join(dir, wbUploadID+".png")
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, pngBytes) {
		t.Fatalf("file: %v", err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v", st.Mode().Perm())
	}
	if st, _ := os.Stat(dir); st.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", st.Mode().Perm())
	}
	if files := dirFiles(t, dir); len(files) != 1 {
		t.Fatalf("files %v", files)
	}
}

func TestWorkbenchUploadRefusesANonImage(t *testing.T) {
	e, dir := wbUploadEnv(t)
	out := e.h.IntakeWorkbenchUpload(context.Background(), wbUpload(t, e.device, e.workbench(), "doc.pdf", []byte("%PDF-1.4 x")))
	wantOutcome(t, out, wire.StatusFailed, reasonInvalidParams)
	if files := dirFiles(t, dir); len(files) != 0 {
		t.Fatalf("files left %v", files)
	}
}

func TestWorkbenchUploadACrashedIntakeLeavesNoFile(t *testing.T) {
	e, dir := wbUploadEnv(t)
	in := wbUpload(t, e.device, e.workbench(), "shot.png", pngBytes)
	in.Download = func(_ context.Context, dst string) error {
		_ = os.WriteFile(dst, []byte("half"), 0o600)
		return errors.New("connection lost")
	}
	out := e.h.IntakeWorkbenchUpload(context.Background(), in)
	wantOutcome(t, out, wire.StatusFailed, reasonNotFound)
	if files := dirFiles(t, dir); len(files) != 0 {
		t.Fatalf("files left %v", files)
	}
	// What a killed hub leaves (the sealed download, the temp copy) goes at the next start.
	_ = os.MkdirAll(dir, 0o700)
	for _, f := range []string{"." + wbUploadID + ".sealed", ".asset-123.part"} {
		_ = os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600)
	}
	if n, err := SweepRecordingTemps(dir); err != nil || n != 2 {
		t.Fatalf("swept %d (%v)", n, err)
	}
}

// TestWorkbenchUploadRefusals: each refusal is decided before anything is
// downloaded or stored.
func TestWorkbenchUploadRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		edit   func(in *actions.WorkbenchUploadIntake)
		noDir  bool
		reason string
	}{
		"uppercase id":   {edit: func(in *actions.WorkbenchUploadIntake) { in.UploadID = strings.ToUpper(wbUploadID) }, reason: reasonInvalidParams},
		"workbench gone": {edit: func(in *actions.WorkbenchUploadIntake) { in.WorkbenchID = 999_999 }, reason: reasonNotFound},
		"declared size":  {edit: func(in *actions.WorkbenchUploadIntake) { in.Size = chatstore.ImageLimit + 1 }, reason: reasonInvalidParams},
		"header length": {edit: func(in *actions.WorkbenchUploadIntake) {
			in.Descriptor.Header.TotalLength = uint64(chatstore.ImageLimit) + 1
		}, reason: reasonInvalidParams},
		"huge chunks": {edit: func(in *actions.WorkbenchUploadIntake) {
			in.Descriptor.Header.ChunkSize, in.Descriptor.Header.ChunkCount = 1<<30, 1
		}, reason: reasonNotFound},
		"tiny chunks": {edit: func(in *actions.WorkbenchUploadIntake) {
			in.Descriptor.Header.ChunkSize, in.Descriptor.Header.ChunkCount = 1, 1<<20
		}, reason: reasonNotFound},
		"no uploads dir": {edit: func(*actions.WorkbenchUploadIntake) {}, noDir: true, reason: reasonWriteFailed},
	} {
		t.Run(name, func(t *testing.T) {
			e, dir := wbUploadEnv(t)
			if tc.noDir {
				dir = ""
				e.h = Register(actions.NewDispatcher(), Deps{DB: e.db, Store: e.store, Sessions: e.port})
			}
			in := wbUpload(t, e.device, e.workbench(), "shot.png", pngBytes)
			tc.edit(&in)
			downloads := 0
			in.Download = func(context.Context, string) error { downloads++; return nil }
			wantOutcome(t, e.h.IntakeWorkbenchUpload(context.Background(), in), wire.StatusFailed, tc.reason)
			if downloads != 0 {
				t.Fatalf("downloaded %d times", downloads)
			}
			if dir != "" {
				if files := dirFiles(t, dir); len(files) != 0 {
					t.Fatalf("files left %v", files)
				}
			}
		})
	}
}

// fakeLedger is the ledger rows ResolveUploads reads, by plain name.
type fakeLedger map[string][]byte

func (l fakeLedger) Phase(record string) (string, string, []byte, error) {
	echo, ok := l[record]
	if !ok {
		return "", "", nil, nil
	}
	return state.PhaseDone, "", echo, nil
}

func appliedUpload(device secure.ID) []byte {
	b, _ := json.Marshal(map[string]any{"status": "applied",
		"result": map[string]any{"upload_id": wbUploadID, "device_id": device.String()}})
	return b
}

func resolveDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, wbUploadID+".jpg"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestResolveUploadsPendingIsRetryable(t *testing.T) {
	_, err := ResolveUploads(fakeLedger{}, resolveDir(t), secure.ID{1}, []string{wbUploadID})
	if !errors.Is(err, ErrUploadPending) {
		t.Fatalf("err %v", err)
	}
	wantOutcome(t, uploadRefusal(err), wire.StatusFailed, reasonUploadPending)
}

func TestResolveUploadsRefusesAnotherDevicesUpload(t *testing.T) {
	ledger := fakeLedger{actions.WorkbenchUploadPrefix + wbUploadID: appliedUpload(secure.ID{2})}
	_, err := ResolveUploads(ledger, resolveDir(t), secure.ID{1}, []string{wbUploadID})
	if !errors.Is(err, ErrUploadUnknown) {
		t.Fatalf("err %v", err)
	}
	wantOutcome(t, uploadRefusal(err), wire.StatusFailed, reasonInvalidParams)
}

func TestResolveUploadsUnknown(t *testing.T) {
	dev := secure.ID{1}
	ledger := fakeLedger{actions.WorkbenchUploadPrefix + wbUploadID: appliedUpload(dev)}
	for name, tc := range map[string]struct {
		dir string
		ids []string
	}{
		"no file":   {t.TempDir(), []string{wbUploadID}},
		"bad id":    {resolveDir(t), []string{"../x"}},
		"too many":  {resolveDir(t), []string{wbUploadID, wbUploadID, wbUploadID, wbUploadID, wbUploadID}},
		"uppercase": {resolveDir(t), []string{strings.ToUpper(wbUploadID)}},
	} {
		if _, err := ResolveUploads(ledger, tc.dir, dev, tc.ids); !errors.Is(err, ErrUploadUnknown) {
			t.Errorf("%s: err %v", name, err)
		}
	}
	failedRow, _ := json.Marshal(map[string]any{"status": "failed", "reason": reasonInvalidParams})
	failedLedger := fakeLedger{actions.WorkbenchUploadPrefix + wbUploadID: failedRow}
	if _, err := ResolveUploads(failedLedger, resolveDir(t), dev, []string{wbUploadID}); !errors.Is(err, ErrUploadUnknown) {
		t.Errorf("failed upload: err %v", err)
	}
	paths, err := ResolveUploads(ledger, resolveDir(t), dev, []string{wbUploadID})
	if err != nil || len(paths) != 1 || filepath.Base(paths[0]) != wbUploadID+".jpg" {
		t.Fatalf("paths %v, err %v", paths, err)
	}
}

// TestResolveUploadsUnreadableDirIsAReadFailure: only a missing file means
// an unknown upload; a folder that cannot be read is the Mac's failure.
func TestResolveUploadsUnreadableDirIsAReadFailure(t *testing.T) {
	dev := secure.ID{1}
	ledger := fakeLedger{actions.WorkbenchUploadPrefix + wbUploadID: appliedUpload(dev)}
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := ResolveUploads(ledger, notADir, dev, []string{wbUploadID})
	if err == nil || errors.Is(err, ErrUploadUnknown) || errors.Is(err, ErrUploadPending) {
		t.Fatalf("err %v", err)
	}
	wantOutcome(t, uploadRefusal(err), wire.StatusFailed, reasonWriteFailed)
}

func TestPhoneUploadsSweepDropsOldFiles(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	for name, age := range map[string]time.Duration{"old.png": 8 * 24 * time.Hour, "new.png": 24 * time.Hour} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	n, err := SweepPhoneUploads(dir, now.Add(-PhoneUploadsKeptFor))
	if err != nil || n != 1 {
		t.Fatalf("swept %d (%v)", n, err)
	}
	if files := dirFiles(t, dir); len(files) != 1 || files[0] != "new.png" {
		t.Fatalf("files %v", files)
	}
	if n, err := SweepPhoneUploads(filepath.Join(dir, "missing"), now); err != nil || n != 0 {
		t.Fatalf("missing dir: %d %v", n, err)
	}
}

// TestAnUploadSurvivesAHubRestart: an upload stored through the processor
// and the real intake is found by ResolveUploads after the hub restarts:
// the state store is closed and reopened over the same files, and the
// reopened ledger plus the uploads folder are all ResolveUploads reads.
func TestAnUploadSurvivesAHubRestart(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	stateDir, uploads := t.TempDir(), filepath.Join(t.TempDir(), "phone_uploads")
	e := newEnv(t)
	wb := e.workbench()
	st, err := state.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	ident, err := identity.New()
	if err != nil {
		t.Fatal(err)
	}
	keys, err := identity.NewKeyring(ident, st, clock)
	if err != nil {
		t.Fatal(err)
	}
	fake := memfake.New(transport.KindRelay, clock)
	disp := actions.NewDispatcher()
	Register(disp, Deps{DB: e.db, Store: st, Sessions: e.port, UploadsDir: uploads, Clock: clock})
	proc := actions.NewProcessor(actions.Config{
		Store: st, Transport: fake, Sealer: secure.NewSealer(keys), Opener: secure.NewOpener(keys, keys), Keys: keys,
		Dispatcher: disp, HubRelayID: "hubrelaytest", Clock: clock,
	})
	meta, _ := keys.MetaKey()
	epoch, _ := keys.CurrentEpoch()
	ph, err := hubtest.New(hubtest.Config{
		Hub: keys.HubID(), HubKX: ident.Agreement.PublicKey(), MetaKey: meta, Epoch: epoch,
		HubRelayID: "hubrelaytest", Transport: fake, Clock: clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WithTx(ctx, func(tx *sql.Tx) error { return state.LinkDevice(tx, ph.Device()) }); err != nil {
		t.Fatal(err)
	}
	sealed, desc, err := secure.EncryptAsset(pngBytes, secure.ID{3}, make([]byte, 32), 1024)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"upload_id": wbUploadID, "workbench_id": wb, "name": "shot.png",
		"mime": "image/png", "size": len(pngBytes), "device_id": ph.ID().String(), "status": "pending"})
	if _, err := ph.WriteWorkbenchUpload(wbUploadID, body, &desc, sealed); err != nil {
		t.Fatal(err)
	}
	if _, err := proc.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := ph.Sync(); err != nil {
		t.Fatal(err)
	}
	if echo := ph.WorkbenchUploadEchoes[wbUploadID]; echo["status"] != wire.StatusApplied {
		t.Fatalf("echo %v", echo)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2, err := state.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st2.Close() })
	paths, err := ResolveUploads(st2, uploads, ph.ID(), []string{wbUploadID})
	if err != nil || len(paths) != 1 {
		t.Fatalf("paths %v, err %v", paths, err)
	}
	if got, err := os.ReadFile(paths[0]); err != nil || !bytes.Equal(got, pngBytes) {
		t.Fatalf("file: %v", err)
	}
	if _, err := ResolveUploads(st2, uploads, secure.ID{9}, []string{wbUploadID}); !errors.Is(err, ErrUploadUnknown) {
		t.Fatalf("another device: %v", err)
	}
}
