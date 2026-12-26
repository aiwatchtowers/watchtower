package agentbrowser

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/browserwire"
)

// opens makes the Desktop open any page.
func (f *cli) opens() {
	f.desk.Answer(browserwire.CmdOpen, map[string]string{"url": "https://example.com/", "title": "Example Domain"})
}

func (f *cli) installs() int {
	n := 0
	for _, c := range f.desk.Cmds() {
		if c == browserwire.CmdInstallGrant {
			n++
		}
	}
	return n
}

// A newer request leaves the grant in force alone until the owner answers
// it, and for good when the owner refuses.
func TestBrowserGrant_OlderStaysUntilTheNewerIsAllowed(t *testing.T) {
	for name, answer := range map[string]string{"waits": "", "refused": `{"answers":[],"dismissed":true}`} {
		t.Run(name, func(t *testing.T) {
			f := newCLI(t)
			older := f.granted(t, optNone, "example.com")
			f.opens()
			newer := f.file(t, "example.net")
			if answer != "" {
				f.answer(t, newer, answer)
			}
			for range 2 {
				_, err := f.run(t, VerbOpen, VerbArgs{URL: "https://example.com/"})
				require.NoError(t, err)
				_, err = f.run(t, VerbOpen, VerbArgs{URL: "https://example.net/"})
				requireWireCode(t, err, browserwire.CodeOutsideGrant)
			}
			assert.Equal(t, 1, f.installs())
			assert.Equal(t, answer != "", f.grantOf(t, newer).EndedAt.Valid, "only a refused one is over")
			rows := f.audit(t)
			require.NotEmpty(t, rows)
			assert.Equal(t, older, rows[0].AskID, "the verb ran on the older grant")
		})
	}
}

// An allowed newer grant replaces the older whole, even while the Desktop
// has not ended the older row yet.
func TestBrowserGrant_NewerAllowedReplacesWhole(t *testing.T) {
	f := newCLI(t)
	f.granted(t, optNone, "example.com")
	f.opens()
	newer := f.file(t, "example.net")
	f.answer(t, newer, grantAnswer(optNone, ""))
	_, err := f.run(t, VerbOpen, VerbArgs{URL: "https://example.net/"})
	require.NoError(t, err)
	assert.Equal(t, 2, f.installs())
	_, err = f.run(t, VerbOpen, VerbArgs{URL: "https://example.com/"})
	requireWireCode(t, err, browserwire.CodeOutsideGrant)
}

// A request filed, then allowed and installed, while a verb runs: the first
// does not disturb the verb, the second ends what it ran on.
func TestBrowserGrant_NewerWhileAVerbRuns(t *testing.T) {
	for name, allow := range map[string]bool{"filed": false, "allowed": true} {
		t.Run(name, func(t *testing.T) {
			f := newCLI(t)
			f.granted(t, optNone, "example.com")
			f.desk.On(browserwire.CmdEval, func(json.RawMessage) (any, *browserwire.Error) {
				newer := f.file(t, "example.net")
				if allow {
					won, err := f.d.SetBrowserGrantDecision(context.Background(), f.grantOf(t, newer).ID, []string{"example.net"}, "none", time.Now())
					assert.NoError(t, err)
					assert.True(t, won)
				}
				return map[string]string{"json": fmt.Sprintf("%q", make([]byte, inlineLimit+1))}, nil
			})
			res, err := f.run(t, VerbEval, VerbArgs{JS: "document.title"})
			if allow {
				requireWireCode(t, err, browserwire.CodeNoGrant)
				assert.Contains(t, err.Error(), "a newer grant replaced")
				return
			}
			require.NoError(t, err)
			assert.NotEmpty(t, res.Path)
		})
	}
}

// The call that read a newer answer died before its install, so the Desktop
// is still on the older grant: within the window a verb says to wait, after
// it the verb installs the newer one.
func TestBrowserGrant_NewerNeverInstalled(t *testing.T) {
	f := newCLI(t)
	f.granted(t, optNone, "example.com")
	newer := f.file(t, "example.net")
	_, err := f.d.SetBrowserGrantDecision(context.Background(), f.grantOf(t, newer).ID, []string{"example.net"}, "none", time.Now())
	require.NoError(t, err)
	f.desk.On(browserwire.CmdOpen, func(json.RawMessage) (any, *browserwire.Error) {
		if f.installs() < 2 {
			return nil, &browserwire.Error{Code: browserwire.CodeOutsideGrant, Message: "example.net is outside the grant"}
		}
		return map[string]string{"url": "https://example.net/", "title": "Example"}, nil
	})
	_, err = f.run(t, VerbOpen, VerbArgs{URL: "https://example.net/"})
	requireWireCode(t, err, browserwire.CodeNoGrant)
	assert.Contains(t, err.Error(), "still being set up")
	assert.Equal(t, 1, f.installs())
	f.deps.Now = func() time.Time { return time.Now().Add(installWindow + time.Minute) }
	_, err = f.run(t, VerbOpen, VerbArgs{URL: "https://example.net/"})
	require.NoError(t, err)
	assert.Equal(t, 2, f.installs())
}

// A verb that names no host cannot tell which grant it acts under: it waits
// for a newer grant the owner decided, and runs on the older one while the
// newer only waits for the owner.
func TestBrowserGrant_HostlessVerbWhileTheNewerIsSetUp(t *testing.T) {
	verbs := map[string]VerbArgs{VerbRead: {}, VerbAct: {Ref: "o1", Action: "click"}, VerbEval: {JS: "1"}, VerbScreenshot: {}}
	for verb, args := range verbs {
		for name, decided := range map[string]bool{"newer waits": false, "newer decided": true} {
			t.Run(verb+" "+name, func(t *testing.T) {
				f := newCLI(t)
				f.granted(t, optNone, "example.com")
				newer := f.file(t, "example.net")
				if decided {
					_, err := f.d.SetBrowserGrantDecision(context.Background(), f.grantOf(t, newer).ID, []string{"example.net"}, "none", time.Now())
					require.NoError(t, err)
				}
				before := len(f.desk.Cmds())
				_, err := f.run(t, verb, args)
				sent := f.desk.Cmds()[before:]
				if decided {
					requireWireCode(t, err, browserwire.CodeNoGrant)
					assert.Contains(t, err.Error(), "the grant is still being set up; try again in a minute")
					assert.Equal(t, []string{browserwire.CmdEnsure}, sent, "nothing reached the page")
					return
				}
				assert.Len(t, sent, 2, "the verb reached the page: %v", sent)
			})
		}
	}
}

// The call that installed the newer grant itself goes on, though the Desktop
// has not ended the older row yet.
func TestBrowserGrant_HostlessVerbInstallsTheNewer(t *testing.T) {
	f := newCLI(t)
	f.granted(t, optNone, "example.com")
	f.desk.Answer(browserwire.CmdEval, map[string]string{"json": "1"})
	f.answer(t, f.file(t, "example.net"), grantAnswer(optNone, ""))
	_, err := f.run(t, VerbEval, VerbArgs{JS: "1"})
	require.NoError(t, err)
	assert.Equal(t, 2, f.installs())
}
