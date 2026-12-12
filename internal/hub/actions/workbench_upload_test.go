package actions

import (
	"context"
	"encoding/json"
	"testing"

	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/wire"
)

// wbUploadWorld installs a scripted workbench upload intake.
type wbUploadWorld struct {
	*world
	next   Outcome
	calls  []WorkbenchUploadIntake
	nudged []string
}

func newWBUploadWorld(t *testing.T) *wbUploadWorld {
	w := &wbUploadWorld{world: newWorld(t, transport.KindRelay)}
	w.disp.SetWorkbenchUploads(func(_ context.Context, in WorkbenchUploadIntake) Outcome {
		w.calls = append(w.calls, in)
		return w.next
	}, nil)
	w.proc.cfg.Nudge = func(k []string) { w.nudged = append(w.nudged, k...) }
	return w
}

func (w *wbUploadWorld) upload(id string, device *secure.ID) {
	w.t.Helper()
	m := map[string]any{"upload_id": id, "workbench_id": 3, "name": "shot.png", "mime": "image/png",
		"size": 8, "status": "pending"}
	if device != nil {
		m["device_id"] = device.String()
	}
	body, _ := json.Marshal(m)
	if _, err := w.phone.WriteWorkbenchUpload(id, body, nil, nil); err != nil {
		w.t.Fatal(err)
	}
}

func (w *wbUploadWorld) echo(id string) map[string]any {
	w.t.Helper()
	w.sync(w.phone)
	e, ok := w.phone.WorkbenchUploadEchoes[id]
	if !ok {
		w.t.Fatalf("no echo of workbench upload %s", id)
	}
	return e
}

// TestWorkbenchUploadTwiceStoresOnce: the same upload record read twice is
// handed to the intake once and answered with the same echo; the stored
// outcome names the uploading device (ResolveUploads checks it), and a stored
// upload refreshes no slice.
func TestWorkbenchUploadTwiceStoresOnce(t *testing.T) {
	w := newWBUploadWorld(t)
	w.next = Outcome{Status: wire.StatusApplied, Result: map[string]any{"upload_id": "u-1"}}
	id := w.phone.ID()
	w.upload("u-1", &id)
	w.pass()
	e := w.echo("u-1")
	if e["status"] != wire.StatusApplied || e["upload_id"] != "u-1" || e["name"] != "shot.png" ||
		e["workbench_id"] != float64(3) || e["error_message"] != nil || e["reason"] != nil {
		t.Fatalf("echo %v", e)
	}
	if len(w.calls) != 1 || w.calls[0].WorkbenchID != 3 || w.calls[0].Name != "shot.png" || w.calls[0].Device != id ||
		w.calls[0].Size != 8 || w.calls[0].Mime != "image/png" || w.calls[0].UploadID != "u-1" {
		t.Fatalf("intake calls %+v", w.calls)
	}
	if len(w.nudged) != 0 {
		t.Fatalf("a stored upload refreshed %v", w.nudged)
	}
	_, _, stored, err := w.st.Phase(WorkbenchUploadPrefix + "u-1")
	if err != nil {
		t.Fatal(err)
	}
	if dev, ok := UploadDevice(stored); !ok || dev != id.String() {
		t.Fatalf("stored upload names %q (%v)", dev, ok)
	}

	w.upload("u-1", &id)
	w.pass()
	if len(w.calls) != 1 {
		t.Fatalf("a stored upload was taken again: %d calls", len(w.calls))
	}
	if e := w.echo("u-1"); e["status"] != wire.StatusApplied || e["upload_id"] != "u-1" {
		t.Fatalf("replayed echo %v", e)
	}
}
