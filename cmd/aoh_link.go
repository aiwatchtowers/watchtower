package cmd

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/aoh/link"
	"watchtower/internal/hub"
)

const (
	aohLinkVerb   = "link this host as the workspace's always-on hub"
	aohAcceptVerb = "accept an always-on hub into the workspace"

	// aohBackgroundHint is the line `aoh link` ends with: background AI
	// stays the owner's own consent, never run from here.
	aohBackgroundHint = "Next: watchtower ai background allow"
)

var aohLinkCmd = &cobra.Command{
	Use:   "link",
	Short: "Set this host up as the workspace's always-on hub",
	Long: `Installs the Watchtower service, pairs your phone with this host's hub
(QR code and a four-digit check) and then links this host to your Mac's
workspace: it prints a link code to enter on the Mac in
"watchtower aoh accept", and both hosts show the same four digits for you
to confirm. A host that already has a phone skips the
pairing with --no-pair.`,
	Args: cobra.NoArgs,
	RunE: runAOHLink,
}

var aohAcceptCmd = &cobra.Command{
	Use:   "accept",
	Short: "Accept an always-on hub into this Mac's workspace",
	Long: `Run on the Mac and enter the code "watchtower aoh link" printed on the
always-on host when asked (or pipe it in with --code -, its first line).
Both hosts show the same four digits; confirm on each.

--resume finishes a link that stopped after both confirmations (the Mac or
its hub closed, or the always-on host has not confirmed it holds the key
yet), without a new code.

--code <code> passes the code as an argument, for the Desktop app's
--json --stream use: there the events are JSON lines and the answer is read
from stdin as {"confirm": true}. A code typed on the command line stays in
the shell history; at a terminal prefer the prompt.`,
	Args: cobra.NoArgs,
	RunE: runAOHAccept,
}

var (
	aohLinkFlagNoPair  bool
	aohAcceptFlagCode  string
	aohAcceptFlagJSON  bool
	aohAcceptFlagStrm  bool
	aohAcceptFlagResum bool
	aohLinkHubWait     = 30 * time.Second // how long `aoh link` waits for the new service's hub
	aohLinkHubWaitStep = 250 * time.Millisecond
)

// The steps of `aoh link` before the workspace link (test seams).
var (
	aohServiceInstall = func(cmd *cobra.Command, _ []string) error { return installService(cmd, false) }
	aohPhonePair      = runHubPairTTY
)

func init() {
	aohLinkCmd.Flags().BoolVar(&aohLinkFlagNoPair, "no-pair", false, "skip pairing a phone with this host")
	aohAcceptCmd.Flags().StringVar(&aohAcceptFlagCode, "code", "", "the link code the always-on host printed")
	aohAcceptCmd.Flags().BoolVar(&aohAcceptFlagJSON, "json", false, "print events as JSON lines (with --stream)")
	aohAcceptCmd.Flags().BoolVar(&aohAcceptFlagStrm, "stream", false, "stream events (with --json)")
	aohAcceptCmd.Flags().BoolVar(&aohAcceptFlagResum, "resume", false, "finish a link that stopped after both confirmations")
	aohCmd.AddCommand(aohLinkCmd, aohAcceptCmd)
}

// runAOHLink is `aoh link` on the always-on host: service install (its
// refusal is returned as it is), hub pair, then the workspace link through
// the running hub. It ends with the background AI hint and never runs it.
func runAOHLink(cmd *cobra.Command, _ []string) error {
	if err := refuseUnderAgent(aohLinkVerb); err != nil {
		return err
	}
	if err := aohServiceInstall(cmd, nil); err != nil {
		return err
	}
	c, err := aohDialHub(true)
	if err != nil {
		return err
	}
	_ = c.Close() // the hub of the new service runs: pair opens its own stream
	if !aohLinkFlagNoPair {
		if err := aohPhonePair(cmd); err != nil {
			return err
		}
	}
	if c, err = aohDialHub(false); err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if err := aohLinkStream(cmd, bufio.NewReader(cmd.InOrStdin()), c, hub.ControlRequest{Op: hub.OpAOHLink}, false); err != nil {
		return err
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), aohBackgroundHint)
	return err
}

// runAOHAccept is `aoh accept` on the Mac (the primary): the code from the
// prompt, stdin (--code -) or --code; --resume sends none.
func runAOHAccept(cmd *cobra.Command, _ []string) error {
	if err := refuseUnderAgent(aohAcceptVerb); err != nil {
		return err
	}
	if aohAcceptFlagJSON != aohAcceptFlagStrm {
		return usageError("aoh accept takes --json and --stream together")
	}
	in := bufio.NewReader(cmd.InOrStdin())
	code := strings.TrimSpace(aohAcceptFlagCode)
	switch {
	case aohAcceptFlagResum && code != "":
		return usageError("aoh accept takes --resume or a code, not both")
	case aohAcceptFlagResum:
	case code == "-" || code == "" && stdinIsTTY():
		if code == "" {
			// With --json, stdout carries JSON lines only.
			w := cmd.OutOrStdout()
			if aohAcceptFlagJSON {
				w = cmd.ErrOrStderr()
			}
			_, _ = fmt.Fprint(w, "Link code from the always-on host: ")
		}
		line, err := in.ReadString('\n')
		if code = strings.TrimSpace(line); code == "" {
			if err == nil {
				err = errors.New("empty line")
			}
			return usageError("aoh accept read no link code (%v)", err)
		}
	case code == "":
		return usageError("aoh accept needs the code `watchtower aoh link` printed: at a terminal it asks, else pass --code - and pipe it in")
	}
	c, err := aohDialHub(false)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	return aohLinkStream(cmd, in, c, hub.ControlRequest{Op: hub.OpAOHAccept, Code: code}, aohAcceptFlagJSON)
}

// aohDialHub connects to the running hub; wait gives a just installed
// service up to aohLinkHubWait to start it.
func aohDialHub(wait bool) (*hub.ControlClient, error) {
	dir, err := hubDir()
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(aohLinkHubWait)
	for {
		c, err := hub.Dial(dir)
		if err == nil {
			return c, nil
		}
		if !wait || time.Now().After(deadline) {
			return nil, errors.New("the hub is not running")
		}
		time.Sleep(aohLinkHubWaitStep)
	}
}

// aohLine is one read: a hub answer or the owner's line.
type aohLine struct {
	a   hub.ControlAnswer
	err error
}

// aohLinkStream sends r on c and narrates the link until aoh_done: the
// code (aoh link), the SAS prompt and the outcome. asJSON prints each
// event as a JSON line and reads {"confirm":…} lines from stdin. A failed
// link returns its own text: a relay refusal is the relay's words.
func aohLinkStream(cmd *cobra.Command, in *bufio.Reader, c *hub.ControlClient, r hub.ControlRequest, asJSON bool) error {
	out := cmd.OutOrStdout()
	if err := c.Send(r); err != nil {
		return errors.New("the hub is not running")
	}
	done := make(chan struct{})
	defer close(done)
	events := make(chan aohLine)
	go func() {
		for {
			a, err := c.Next()
			select {
			case events <- aohLine{a, err}:
			case <-done:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	var (
		answers <-chan bool
		shown   string // the SAS on screen: the answer names it
	)
	first := true
	for {
		select {
		case yes, ok := <-answers:
			answers = nil
			if !ok {
				yes = false // stdin closed: no
			}
			if err := c.Send(hub.ControlRequest{Op: hub.OpAOHConfirm, Confirm: yes, Code: shown}); err != nil {
				return errors.New("the hub stopped during the link")
			}
		case n := <-events:
			if n.err != nil {
				return errors.New("the hub stopped during the link")
			}
			a := n.a
			if first && a.Event == "" {
				first = false
				if !a.OK {
					return aohStartError(a.Error)
				}
				continue
			}
			if a.Event == "" {
				if !a.OK {
					return fmt.Errorf("the hub refused the answer (%s)", a.Error)
				}
				continue // the answer to aoh_confirm
			}
			if asJSON {
				if err := json.NewEncoder(out).Encode(aohJSONEvent(a)); err != nil {
					return err
				}
			}
			switch a.Event {
			case hub.EventAOHCode:
				if !asJSON {
					aohPrintCode(out, a)
				}
			case hub.EventAOHSAS:
				shown = a.Code
				if !asJSON {
					_, _ = fmt.Fprintf(out, "Both hosts should show %s. Same on both? [y/N] ", a.Code)
				}
				answers = aohReadAnswer(in, asJSON, done)
			case hub.EventAOHDone:
				if !asJSON {
					if a.OK {
						_, _ = fmt.Fprintln(out, "Linked.")
					}
					aohPrintNoKey(out, a.NoKey)
				}
				switch {
				case a.OK:
					return nil
				case asJSON:
					return &exitCodeError{code: 1, err: errQuietExit}
				}
				return errors.New(aohDoneText(a))
			}
		}
	}
}

func aohPrintCode(out io.Writer, a hub.ControlAnswer) {
	until := ""
	if a.ExpiresAt != nil {
		until = fmt.Sprintf(" (valid until %s)", a.ExpiresAt.Local().Format("15:04"))
	}
	_, _ = fmt.Fprintf(out, "Link code%s:\n\n  %s\n\nOn your Mac, run:\n  watchtower aoh accept\nand enter this code when it asks.\n\n", until, a.Code)
}

// aohPrintNoKey names the linked phones that got no workspace key.
func aohPrintNoKey(out io.Writer, noKey []link.PhoneSkip) {
	for _, p := range noKey {
		name := p.Name
		if name == "" {
			name = "a phone (" + p.DeviceID + ")"
		}
		_, _ = fmt.Fprintf(out, "No workspace key for %s: %s.\n", name, aohSkipText(p.Reason))
	}
}

// aohSkipText is why a phone got no workspace key.
func aohSkipText(reason string) string {
	switch reason {
	case link.SkipNeedsRelay:
		return "it is linked over iCloud and needs the relay to read the always-on host"
	case link.SkipNotOnRelay:
		return "the relay does not know it; link it again"
	case link.SkipUnlinked:
		return "it was unlinked during the link"
	case link.SkipBadKeys:
		return "its keys are unreadable; link it again"
	case link.SkipHubID:
		return "its relay id belongs to a hub, not a phone; unlink it or pair it again"
	}
	return reason
}

// aohReadAnswer reads the owner's one answer off in: y/yes in a terminal,
// {"confirm":bool} with asJSON; anything else is no. Closed stdin closes
// the channel (a no).
func aohReadAnswer(in *bufio.Reader, asJSON bool, done <-chan struct{}) <-chan bool {
	ch := make(chan bool, 1)
	go func() {
		line, err := in.ReadString('\n')
		if err != nil && line == "" {
			close(ch)
			return
		}
		var yes bool
		if asJSON {
			var v struct {
				Confirm bool `json:"confirm"`
			}
			yes = json.Unmarshal([]byte(line), &v) == nil && v.Confirm
		} else {
			s := strings.ToLower(strings.TrimSpace(line))
			yes = s == "y" || s == "yes"
		}
		select {
		case ch <- yes:
		case <-done:
		}
	}()
	return ch
}

// aohJSONEvent is an event's JSON line.
func aohJSONEvent(a hub.ControlAnswer) map[string]any {
	m := map[string]any{"event": a.Event}
	switch a.Event {
	case hub.EventAOHCode:
		m["code"] = a.Code
		if a.ExpiresAt != nil {
			m["expires_at"] = a.ExpiresAt.UTC().Format(time.RFC3339)
		}
	case hub.EventAOHSAS:
		m["sas"] = a.Code
	case hub.EventAOHDone:
		m["ok"] = a.OK
		if len(a.NoKey) > 0 {
			m["no_key"] = a.NoKey
		}
		if !a.OK {
			m["error"] = a.Error
			m["reason"] = aohDoneText(a)
		}
	}
	return m
}

// aohDoneText is a failed link's line: the link's own text.
func aohDoneText(a hub.ControlAnswer) string {
	if a.Error == hub.AOHErrWaiting {
		return "The keys are sent; waiting for the always-on host to confirm it holds them. " +
			"If its aoh link stopped, run watchtower aoh link --no-pair on it. " +
			"If it prints a new code, accept that code here; " +
			"if it finishes without a code, run watchtower aoh accept --resume."
	}
	if a.Reason != "" {
		return a.Reason
	}
	return "the workspace link failed (" + a.Error + ")"
}

// aohStartError is the line for a refused aoh_link / aoh_accept.
func aohStartError(class string) error {
	switch class {
	case hub.ErrClassHubOff:
		return errors.New("the hub is off; turn it on with: watchtower hub enable")
	case hub.AOHErrNoRelay:
		return errors.New("the hub is not on the relay, which the workspace link needs")
	case hub.AOHErrBusy:
		return errors.New("a workspace link is already running")
	}
	return fmt.Errorf("the hub refused the workspace link (%s)", class)
}
