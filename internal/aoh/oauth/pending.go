package oauth

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"watchtower/internal/fsutil"
)

// pendingDir is the AOH's directory of open flows under its hub dir: one
// 0600 file per flow holding the verifier, the state and, for an MCP
// server, the client the AOH registered. Only the AOH writes it.
const pendingDir = "oauth"

// pending is one open flow on the AOH. It is written (atomically) before
// the request record, so a crash between the two rewrites the same
// challenge from it; it records the outcome before the status record, so a
// crash between a redeem and the status never redeems the code twice.
type pending struct {
	Kind      string     `json:"kind"`
	Provider  string     `json:"provider,omitempty"`
	Verifier  string     `json:"verifier,omitempty"`
	State     string     `json:"state,omitempty"`
	Challenge string     `json:"challenge,omitempty"`
	Redirect  string     `json:"redirect,omitempty"`
	Authorize *Authorize `json:"authorize,omitempty"`
	// MCPClient is the client the AOH registered with an MCP server
	// (secret included); it moves into the connection's saved secret at redeem.
	MCPClient *Client `json:"mcp_client,omitempty"`
	MCPMeta   []byte  `json:"mcp_meta,omitempty"`
	// Redeeming is set before the code goes to the provider: a flow found
	// with it (a crash or a failed save during the redeem) never sends the
	// code again, it ends code_rejected. Stored is set once the grant is
	// stored: a retry (Verify failed, a crash) only maps the account.
	Redeeming bool       `json:"redeeming,omitempty"`
	Stored    *storedRef `json:"stored,omitempty"`
	// Status and Reason, Account: the outcome once the flow ended here.
	Status  string    `json:"status"`
	Reason  string    `json:"reason,omitempty"`
	Account string    `json:"account,omitempty"`
	Created time.Time `json:"created"`
}

// storedRef is the account a flow stored (no secret): what Verify maps.
type storedRef struct {
	Source   string `json:"source"`
	ID       int64  `json:"id"`
	Identity string `json:"identity"`
	Display  string `json:"display"`
}

func (p pending) request() RequestRecord {
	r := RequestRecord{
		Format: Format, Kind: p.Kind, Provider: p.Provider, Status: p.Status,
		Reason: p.Reason, Account: p.Account,
	}
	if p.Status == StatusPending {
		r.State, r.CodeChallenge, r.Redirect, r.Authorize = p.State, p.Challenge, p.Redirect, p.Authorize
		if p.Challenge != "" {
			r.ChallengeMethod = "S256"
		}
	}
	return r
}

type pendingStore struct{ dir string }

func newPendingStore(hubDir string) pendingStore {
	return pendingStore{dir: filepath.Join(hubDir, pendingDir)}
}

func (s pendingStore) path(n string) string { return filepath.Join(s.dir, n+".json") }

// load reads flow n's file; ok false when there is none.
func (s pendingStore) load(n string) (pending, bool, error) {
	buf, err := os.ReadFile(s.path(n))
	if errors.Is(err, fs.ErrNotExist) {
		return pending{}, false, nil
	}
	if err != nil {
		return pending{}, false, fmt.Errorf("aoh oauth: reading flow %s: %w", n, err)
	}
	var p pending
	if err := json.Unmarshal(buf, &p); err != nil {
		return pending{}, false, fmt.Errorf("aoh oauth: flow %s: damaged file: %w", n, err)
	}
	return p, true, nil
}

// save writes flow n's file whole, 0600, in a 0700 directory.
func (s pendingStore) save(n string, p pending) error {
	if err := fsutil.MakePrivateDir(s.dir); err != nil {
		return fmt.Errorf("aoh oauth: flow directory: %w", err)
	}
	buf, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("aoh oauth: flow %s: %w", n, err)
	}
	if err := fsutil.WriteFileAtomic(s.path(n), buf, 0o600); err != nil {
		return fmt.Errorf("aoh oauth: writing flow %s: %w", n, err)
	}
	// The rename is durable only once the directory is synced: a power
	// loss must not bring back a file without the redeeming mark.
	dir, err := os.Open(s.dir)
	if err != nil {
		return fmt.Errorf("aoh oauth: syncing flow %s: %w", n, err)
	}
	defer func() { _ = dir.Close() }()
	if err := dir.Sync(); err != nil {
		return fmt.Errorf("aoh oauth: syncing flow %s: %w", n, err)
	}
	return nil
}

func (s pendingStore) remove(n string) error {
	if err := os.Remove(s.path(n)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("aoh oauth: removing flow %s: %w", n, err)
	}
	return nil
}

// list returns the flow ids with a file.
func (s pendingStore) list() ([]string, error) {
	ents, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("aoh oauth: listing flows: %w", err)
	}
	var out []string
	for _, e := range ents {
		n, ok := strings.CutSuffix(e.Name(), ".json")
		if ok && validFlowID(n) {
			out = append(out, n)
		}
	}
	return out, nil
}
