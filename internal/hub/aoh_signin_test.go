package hub

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"watchtower/internal/aoh/link"
	"watchtower/internal/aoh/oauth"
	"watchtower/internal/db"
	"watchtower/internal/hub/transport"
)

// linkAOH links the rig's hub (primary) with its AOH over control.
func (r *aohRig) linkAOH(ctx context.Context) {
	t := r.t
	t.Helper()
	aohDone := r.runAOH(ctx, true)
	code := <-r.codes
	c := r.dial()
	defer func() { _ = c.Close() }()
	if err := c.Send(ControlRequest{Op: OpAOHAccept, Code: code}); err != nil {
		t.Fatal(err)
	}
	if a := nextAnswer(t, c); !a.OK {
		t.Fatalf("accept: %+v", a)
	}
	a := nextAnswer(t, c)
	<-r.sases
	if err := c.Send(ControlRequest{Op: OpAOHConfirm, Confirm: true, Code: a.Code}); err != nil {
		t.Fatal(err)
	}
	for a = nextAnswer(t, c); a.Event != EventAOHDone; a = nextAnswer(t, c) {
	}
	if !a.OK {
		t.Fatalf("link: %+v", a)
	}
	if err := <-aohDone; err != nil {
		t.Fatalf("AOH: %v", err)
	}
}

type stubProvider struct{}

type stubGrant struct{}

func (stubGrant) Key() string     { return "google:a@example.com" }
func (stubGrant) Display() string { return "a@example.com" }
func (stubGrant) Store(ctx context.Context, env oauth.Env) (string, int64, string, error) {
	res, err := env.DB.ExecContext(ctx, `INSERT INTO google_accounts (email, label, client_id) VALUES ('a@example.com', '', '')`)
	if err != nil {
		return "", 0, "", err
	}
	id, _ := res.LastInsertId()
	return "google", id, "a@example.com", nil
}

func (stubProvider) Exchange(context.Context, oauth.Env, oauth.Redeem) (oauth.Grant, error) {
	return stubGrant{}, nil
}

// TestAOHSigninOverControl: aoh_signin on the primary writes the flow, the
// AOH answers with its challenge, the CLI's callback goes back with
// aoh_signin_code, and the stream ends with the account signed in on the
// AOH. aoh_accounts before any applied/<aoh> says not found.
func TestAOHSigninOverControl(t *testing.T) {
	r := startAOHRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	r.linkAOH(ctx)

	r.runOAuthHost(ctx)

	c := r.dial()
	defer func() { _ = c.Close() }()
	if err := c.Send(ControlRequest{Op: OpAOHAccounts}); err != nil {
		t.Fatal(err)
	}
	if a := nextAnswer(t, c); !a.OK || a.AOHAccounts == nil || a.AOHAccounts.Found {
		t.Fatalf("accounts: %+v", a)
	}
	req := startSignin(t, c)
	if err := c.Send(ControlRequest{Op: OpAOHSigninCode, OAuthCode: &oauth.CodeRecord{Code: "c", State: req.State}}); err != nil {
		t.Fatal(err)
	}
	for {
		a := nextAnswer(t, c)
		if a.Event != EventAOHSigninDone {
			continue
		}
		if !a.OK || a.Name != "a@example.com" {
			t.Fatalf("done: %+v", a)
		}
		break
	}
}

// TestAOHSigninControlCloseCleansUp: the terminal closing at the browser
// step ends the sign-in; the Mac's records go, and the AOH then drops its
// request and its flow file (no verifier left behind).
func TestAOHSigninControlCloseCleansUp(t *testing.T) {
	r := startAOHRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	r.linkAOH(ctx)
	host := r.runOAuthHost(ctx)
	c := r.dial()
	startSignin(t, c)
	_ = c.Close()
	deadline := time.Now().Add(20 * time.Second)
	for {
		entries, _, err := host.Zone.Records(ctx)
		files, _ := os.ReadDir(filepath.Join(r.aohDir, "oauth"))
		if err == nil && len(entries) == 0 && len(files) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("left behind: %d records, %d flow files", len(entries), len(files))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func startSignin(t *testing.T, c *ControlClient) *oauth.RequestRecord {
	t.Helper()
	start := oauth.ClientRecord{Kind: oauth.KindProvider, Provider: "google", Redirect: "http://127.0.0.1:18501/callback",
		Client: oauth.Client{ID: "cid", Secret: "sec"}}
	if err := c.Send(ControlRequest{Op: OpAOHSignin, OAuthStart: &start}); err != nil {
		t.Fatal(err)
	}
	if a := nextAnswer(t, c); !a.OK || a.Op != OpAOHSignin || a.Event != "" {
		t.Fatalf("signin: %+v", a)
	}
	for {
		a := nextAnswer(t, c)
		if a.Event == EventAOHSigninDone {
			t.Fatalf("ended early: %+v", a)
		}
		if a.OAuthRequest != nil {
			if a.OAuthRequest.CodeChallenge == "" || a.OAuthRequest.State == "" {
				t.Fatalf("request: %+v", a.OAuthRequest)
			}
			return a.OAuthRequest
		}
	}
}

// runOAuthHost runs the AOH's oauth host on its tick until ctx ends.
func (r *aohRig) runOAuthHost(ctx context.Context) *oauth.Host {
	t := r.t
	ast, ks, err := link.Open(r.aohDir)
	if err != nil {
		t.Fatal(err)
	}
	host := &oauth.Host{
		Env:       oauth.Env{DB: db.OpenTestDB(t), WorkspaceDir: t.TempDir(), HubDir: r.aohDir},
		Zone:      &oauth.TransportZone{T: r.fake.As(r.aoh.RelayID), Zone: transport.PeerZone(ast.WorkspaceLinkID), Keys: ks},
		Providers: oauth.Providers{"google": stubProvider{}},
	}
	go func() {
		tk := time.NewTicker(10 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
				_ = host.Tick(ctx)
			}
		}
	}()
	return host
}

// TestAOHSigninNotLinked: without a workspace link the sign-in and the
// accounts read end at once with not_linked.
func TestAOHSigninNotLinked(t *testing.T) {
	r := startAOHRig(t)
	c := r.dial()
	defer func() { _ = c.Close() }()
	start := oauth.ClientRecord{Kind: oauth.KindProvider, Provider: "google", Redirect: "http://127.0.0.1:1/cb"}
	for _, req := range []ControlRequest{{Op: OpAOHSignin, OAuthStart: &start}, {Op: OpAOHAccounts}, {Op: OpAOHSigninCode, OAuthCode: &oauth.CodeRecord{}}} {
		if err := c.Send(req); err != nil {
			t.Fatal(err)
		}
		a := nextAnswer(t, c)
		want := AOHErrNotLinked
		if req.Op == OpAOHSigninCode {
			want = ErrClassNoRequest
		}
		if a.Error != want {
			t.Fatalf("%s: %+v", req.Op, a)
		}
	}
}
