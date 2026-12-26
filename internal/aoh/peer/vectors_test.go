package peer

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"watchtower/internal/hub/secure"
)

var updateVectors = flag.Bool("update", false, "rewrite testdata/peer_vectors_v1.json")

// vectors pins the peer record format and the account derivations byte for
// byte, for the Kit's implementation (the phone reads the peer zone).
type vectors struct {
	Secret     string `json:"secret"`
	KeyID      string `json:"key_id"`
	Epoch      uint32 `json:"epoch"`
	Name       string `json:"name"`
	Plain      string `json:"plain"`
	SealNonce  string `json:"seal_nonce"`
	Sealed     string `json:"sealed"`
	AccountKey string `json:"account_key"`
	Generation int    `json:"generation"`
	AcctTag    string `json:"acct_tag"`
	AcctIDTag  string `json:"acct_id_tag"`
}

func TestPeerVectors(t *testing.T) {
	k := WorkspaceKey{ID: "00112233-4455-6677-8899-AABBCCDDEEFF", Epoch: 3}
	for i := range k.Secret {
		k.Secret[i] = byte(i)
	}
	v := vectors{
		Secret: hex.EncodeToString(k.Secret[:]), KeyID: k.ID, Epoch: k.Epoch,
		Name:       JournalName("baseline-1", "host-a", 1, NoAccountTag),
		Plain:      hex.EncodeToString([]byte(`{"format":1,"rows":[]}`)),
		SealNonce:  hex.EncodeToString(bytes.Repeat([]byte{0xa5}, 24)),
		AccountKey: "google:owner@example.com", Generation: 2,
	}
	v.AcctTag = AcctTag(k, v.AccountKey, v.Generation)
	v.AcctIDTag = AcctIDTag(k, v.AccountKey)
	id, _ := k.keyID()
	nonce, _ := hex.DecodeString(v.SealNonce)
	plain, _ := hex.DecodeString(v.Plain)
	sealed, err := secure.SealPeer(k.Secret[:], id, k.Epoch, v.Name, plain, nonce)
	if err != nil {
		t.Fatal(err)
	}
	v.Sealed = hex.EncodeToString(sealed)

	path := filepath.Join("testdata", "peer_vectors_v1.json")
	if *updateVectors {
		out, _ := json.MarshalIndent(v, "", "  ")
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
	var want vectors
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if want != v {
		t.Fatalf("the peer format drifted from the pinned vectors:\n got %+v\nwant %+v", v, want)
	}
	got, err := Open(ring{k.Epoch: k}, want.Name, sealed)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("the vector does not open: %v", err)
	}
}
