package lease

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/secure"
)

var updateLeaseVectors = flag.Bool("update", false, "rewrite testdata/lease_vectors_v1.json")

// leaseVectors pins the sealed lease record byte for byte for the Kit's
// workspace model (the phone opens the lease to route its slices, refresh
// and resends: spec §6.4, AOHLeaseRecordVectorTests).
type leaseVectors struct {
	Secret  string        `json:"secret"`
	KeyID   string        `json:"key_id"`
	Epoch   uint32        `json:"epoch"`
	Name    string        `json:"name"`
	Records []leaseVector `json:"records"`
}

type leaseVector struct {
	Case      string `json:"case"`
	SealNonce string `json:"seal_nonce"`
	Record    Record `json:"record"`
	Plain     string `json:"plain"`
	Sealed    string `json:"sealed"`
}

func TestAOHLeaseVectors(t *testing.T) {
	k := peer.WorkspaceKey{ID: "00112233-4455-6677-8899-AABBCCDDEEFF", Epoch: 3}
	for i := range k.Secret {
		k.Secret[i] = byte(i)
	}
	id, err := secure.ParseID(k.ID)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		rec  Record
	}{
		{"held_by_aoh", Record{Holder: "aoh-hub", Epoch: 4, FinalSeq: map[string]uint64{"primary-hub": 7}, LastWriter: "aoh-hub", Format: 1, Version: "v1.2.3"}},
		{"free_last_writer_aoh", Record{Epoch: 5, FinalSeq: map[string]uint64{"aoh-hub": 12, "primary-hub": 7}, LastWriter: "aoh-hub", Format: 1, Version: "v1.2.3"}},
		{"free_last_writer_primary", Record{Epoch: 6, FinalSeq: map[string]uint64{"primary-hub": 9}, LastWriter: "primary-hub", ReleasedForHandback: true}},
		{"held_by_primary_handback_requested", Record{Holder: "primary-hub", Epoch: 7, LastWriter: "primary-hub", HandbackRequested: true}},
		{"free_released_for_handback_by_aoh", Record{Epoch: 8, FinalSeq: map[string]uint64{"aoh-hub": 14}, LastWriter: "aoh-hub", ReleasedForHandback: true, Format: 1, Version: "v1.2.3"}},
	}
	v := leaseVectors{Secret: hex.EncodeToString(k.Secret[:]), KeyID: k.ID, Epoch: k.Epoch, Name: peer.LeaseName}
	for i, c := range cases {
		plain, err := json.Marshal(c.rec)
		if err != nil {
			t.Fatal(err)
		}
		nonce := bytes.Repeat([]byte{byte(0xb0 + i)}, 24)
		sealed, err := secure.SealPeer(k.Secret[:], id, k.Epoch, peer.LeaseName, plain, nonce)
		if err != nil {
			t.Fatal(err)
		}
		v.Records = append(v.Records, leaseVector{
			Case: c.name, SealNonce: hex.EncodeToString(nonce), Record: c.rec,
			Plain: hex.EncodeToString(plain), Sealed: hex.EncodeToString(sealed),
		})
		// What the hosts open is what the phone is given.
		got, err := peer.Open(vectorRing{k}, peer.LeaseName, sealed)
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("%s: the vector does not open: %v", c.name, err)
		}
	}

	path := filepath.Join("testdata", "lease_vectors_v1.json")
	if *updateLeaseVectors {
		out, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(out, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update once)", err)
	}
	var want leaseVectors
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(want, v) {
		t.Fatalf("the lease record format drifted from the pinned vectors:\n got %+v\nwant %+v", v, want)
	}
}

type vectorRing struct{ k peer.WorkspaceKey }

func (r vectorRing) Key(epoch uint32) (peer.WorkspaceKey, bool) { return r.k, epoch == r.k.Epoch }
