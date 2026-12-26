package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/browserwire"
	"watchtower/internal/db"
)

// browserDial is browserwire.Dial; a test seam.
var browserDial = browserwire.Dial

var (
	flagBrowserMode     string
	flagBrowserFind     string
	flagBrowserOffset   int
	flagBrowserMaxChars int
)

func init() {
	verb := func(use, short string, args cobra.PositionalArgs, name string, read func(args []string) agentbrowser.VerbArgs) *cobra.Command {
		c := &cobra.Command{Use: use, Short: short, Args: args, RunE: func(cmd *cobra.Command, args []string) error {
			res, err := callBrowser(cmd, name, read(args))
			return answerBrowser(cmd, name, res, err)
		}}
		// In place of the root's, which it runs (as config does): with an old
		// db.schema_format that one opens the database before the verb.
		c.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
			err := ensureSchemaFormat(cmd, args)
			if err == nil {
				return nil
			}
			if cfg, cerr := workspaceConfigFromFlags(); cerr == nil {
				err = browserOpenError(cmd.Context(), cfg.DBPath(), err)
			}
			return answerBrowser(cmd, name, agentbrowser.Result{}, err)
		}
		c.Flags().BoolVar(&flagBrowserJSON, "json", false, "output JSON")
		browserCmd.AddCommand(c)
		return c
	}
	none := func([]string) agentbrowser.VerbArgs { return agentbrowser.VerbArgs{} }

	verb("open <url>", "Open a page of the granted domains", cobra.ExactArgs(1), agentbrowser.VerbOpen,
		func(a []string) agentbrowser.VerbArgs { return agentbrowser.VerbArgs{URL: a[0]} })
	read := verb("read", "Read the page: an outline with refs, or another view of it", cobra.NoArgs, agentbrowser.VerbRead,
		func([]string) agentbrowser.VerbArgs {
			return agentbrowser.VerbArgs{Mode: flagBrowserMode, Find: flagBrowserFind, Offset: flagBrowserOffset, MaxChars: flagBrowserMaxChars}
		})
	read.Flags().StringVar(&flagBrowserMode, "mode", agentbrowser.ReadModes[0], "view of the page: outline, aria, text, tables or links")
	read.Flags().StringVar(&flagBrowserFind, "find", "", "only the parts around this text")
	read.Flags().IntVar(&flagBrowserOffset, "offset", 0, "start this many characters in")
	read.Flags().IntVar(&flagBrowserMaxChars, "max-chars", agentbrowser.DefaultMaxChars, "at most this many characters")
	verb("act <ref> click|type|press|select [text]", "Click, type, press a key or select at a ref of the last read",
		cobra.RangeArgs(2, 3), agentbrowser.VerbAct, func(a []string) agentbrowser.VerbArgs {
			v := agentbrowser.VerbArgs{Ref: a[0], Action: a[1]}
			if len(a) == 3 {
				v.Text = &a[2]
			}
			return v
		})
	verb("eval <js>", "Run a script in the page. The owner is asked each time and has 90 seconds to answer.", cobra.ExactArgs(1), agentbrowser.VerbEval,
		func(a []string) agentbrowser.VerbArgs { return agentbrowser.VerbArgs{JS: a[0]} })
	verb("screenshot", "Save a picture of the visible page and print its path", cobra.NoArgs, agentbrowser.VerbScreenshot, none)
	verb("login <host>", "Ask the owner to sign in to a granted host; run it again to save the login", cobra.ExactArgs(1), agentbrowser.VerbLogin,
		func(a []string) agentbrowser.VerbArgs { return agentbrowser.VerbArgs{Host: a[0]} })
}

// msgBrowserDatabaseBusy is a verb's answer when another process holds the
// database while Watchtower runs.
const msgBrowserDatabaseBusy = "Watchtower's database is busy; nothing was done. Try again in a moment."

// answerBrowser prints a verb's answer; a refusal's exit code is
// agentbrowser.ExitCode.
func answerBrowser(cmd *cobra.Command, verb string, res agentbrowser.Result, err error) error {
	out := cmd.OutOrStdout()
	if flagBrowserJSON {
		if perr := printBrowserJSON(out, verb, res, err); perr != nil {
			err = errors.Join(err, perr)
		}
	} else if err == nil {
		fmt.Fprintln(out, res.Text)
	}
	if err != nil {
		return &exitCodeError{code: agentbrowser.ExitCode(err), err: err}
	}
	return nil
}

// callBrowser runs one verb as the session or chat it is called from.
func callBrowser(cmd *cobra.Command, verb string, args agentbrowser.VerbArgs) (agentbrowser.Result, error) {
	ctx := cmd.Context()
	cwd, err := os.Getwd()
	if err != nil {
		return agentbrowser.Result{}, fmt.Errorf("reading the working folder: %w", err)
	}
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return agentbrowser.Result{}, err
	}
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return agentbrowser.Result{}, browserOpenError(ctx, cfg.DBPath(), fmt.Errorf("opening database: %w", err))
	}
	defer database.Close()
	key, _, err := agentbrowser.ResolveKey(ctx, database, os.Getenv, cwd)
	if err != nil {
		return agentbrowser.Result{}, err
	}
	installApprovalHook(cfg, database) // login files a chat's sign-in card
	return agentbrowser.Run(ctx, agentbrowser.Deps{DB: database, Dial: browserDial, Cwd: cwd, PID: os.Getpid(),
		SigninCard: agentbrowser.ChatSigninCard(database)}, key, verb, args)
}

// browserOpenError is the answer to a database that did not open. The socket
// knows two reasons better: a sandbox that blocks the one blocks the other
// too (F12), and at its launch the app encrypts or migrates the file, locked,
// before it listens. Another locked file is one to try again.
func browserOpenError(ctx context.Context, dbPath string, err error) error {
	cwd, cerr := os.Getwd()
	if cerr != nil {
		return err
	}
	isBusy := db.IsBusy(err) || errors.Is(err, db.ErrMigrationInProgress)
	var we *browserwire.Error
	cl, derr := browserDial(ctx, browserwire.SocketPath(dbPath), browserwire.Hello{Cwd: cwd, PID: os.Getpid(), V: browserwire.Version})
	if derr == nil {
		_ = cl.Close()
	} else if errors.As(derr, &we) && (we.Message == browserwire.MsgSandboxBlocked || isBusy && we.Code == browserwire.CodeNoDesktop) {
		return we
	}
	if isBusy {
		return &browserwire.Error{Code: browserwire.CodeFailed, Message: msgBrowserDatabaseBusy}
	}
	return err
}

// printBrowserJSON prints a verb's answer, or its refusal as code and
// message.
func printBrowserJSON(out io.Writer, verb string, res agentbrowser.Result, err error) error {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	if err == nil {
		return enc.Encode(struct {
			Verb string `json:"verb"`
			OK   bool   `json:"ok"`
			agentbrowser.Result
		}{verb, true, res})
	}
	code, message := browserwire.CodeFailed, err.Error()
	var we *browserwire.Error
	if errors.As(err, &we) {
		code, message = we.Code, we.Message
	} else if msg, ok := explainKeyError(err); ok {
		message = msg // never the opener's text, which names the file
	}
	return enc.Encode(struct {
		Verb    string `json:"verb"`
		OK      bool   `json:"ok"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}{verb, false, code, message})
}
