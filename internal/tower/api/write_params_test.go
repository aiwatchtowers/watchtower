package api_test

import (
	"encoding/json"
	"testing"

	"watchtower/internal/tower/api"
)

func TestActRequestCarriesPressID(t *testing.T) {
	const in = `{"request_id":"r1","press_id":"6f1c2d3e-0000-4000-8000-0000000000aa","target":"a12","verb":"done","params":{}}`
	var req api.ActRequest
	if err := json.Unmarshal([]byte(in), &req); err != nil {
		t.Fatal(err)
	}
	if req.PressID != "6f1c2d3e-0000-4000-8000-0000000000aa" || req.RequestID != "r1" {
		t.Fatalf("got press_id=%q request_id=%q", req.PressID, req.RequestID)
	}

	out, err := json.Marshal(api.ActRequest{WriteParams: api.WriteParams{RequestID: "r1"}, Target: "a12", Verb: "done"})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m["press_id"]; ok {
		t.Fatalf("empty press_id must be omitted: %s", out)
	}
}
