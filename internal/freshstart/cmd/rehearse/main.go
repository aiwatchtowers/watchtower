// Command rehearse runs the one-time clearing of the Inbox (the fresh start)
// on a copy of a Watchtower database, one step per call:
//
//	rehearse <folder> <step>
//
// The folder holds the copy, watchtower.db, and a file rehearsal.marker. The
// tool refuses the live database (folder.go) before it opens anything. It
// prints table names, counts, durations, hashes and schema versions, never a
// value of a row and never the text of an error that can quote one
// (reason.go). It is a tool of one rehearsal and no part of the product: see
// README.md beside it.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/dbkey"
)

// The exit codes. Only 0 says that the step did what it is for.
const (
	exitDone    = 0
	exitFailed  = 1
	exitRefused = 2
)

// configPathEnv is cmd's variable that names another config file. The tool
// reads no config: a shell that has it set is set up for something else.
const configPathEnv = "WATCHTOWER_CONFIG_PATH"

// rehearsal is one call: the resolved folder, the copy in it, the arguments
// after the step.
type rehearsal struct {
	folder string
	dbPath string
	args   []string
	out    io.Writer
}

func (r *rehearsal) printf(format string, args ...any) { fmt.Fprintf(r.out, format+"\n", args...) }

// steps are the steps by name.
var steps = map[string]func(*rehearsal, context.Context) error{
	"probe":      (*rehearsal).probe,
	"migrate":    (*rehearsal).migrate,
	"count":      (*rehearsal).count,
	"journal-on": (*rehearsal).journalOn,
	"clear":      (*rehearsal).clear,
	"detect":     (*rehearsal).detect,
	"owner-view": (*rehearsal).ownerView,
}

// The two things a test puts its own answer in place of. Nothing in the
// tool's files sets them, so no argument and no variable of the environment
// reaches them.
var (
	askSandbox = kernelSandbox
	askLive    = liveRoot
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

// run is one call of the tool: every refusal first, then the step.
func run(args []string, out, errOut io.Writer) (code int) {
	r, step, err := accept(args)
	if err != nil {
		fmt.Fprintf(errOut, "refused: %s\n", reason(err))
		return exitRefused
	}
	r.out = out

	// The product logs through the standard logger (slog's default too), and
	// such a line can quote a row. Only their number is shown.
	hidden := &lineCounter{}
	before := log.Writer()
	log.SetOutput(hidden)
	defer log.SetOutput(before)

	defer db.SetKeySource(db.SetKeySource(existingKey{store: dbkey.NewStore(dbkey.SystemKeychain()), folder: r.folder}))
	defer func() {
		if p := recover(); p != nil { // its text can quote a row
			fmt.Fprintf(errOut, "%s: FAILED: a panic of type %T\n", step, p)
			code = exitFailed
		}
	}()

	r.printf("in the background band: %s", backgroundBand())
	err = steps[step](r, context.Background())
	if hidden.lines > 0 {
		r.printf("%s: %d lines of the product's log are not shown", step, hidden.lines)
	}
	if err != nil {
		fmt.Fprintf(errOut, "%s: FAILED: %s\n", step, reason(err))
		return exitFailed
	}
	r.printf("%s: done", step)
	return exitDone
}

// accept checks everything that can be checked without opening a database,
// the sandbox before any path is looked at.
func accept(args []string) (*rehearsal, string, error) {
	if err := denied("", ""); err != nil {
		return nil, "", err
	}
	if len(args) < 2 {
		return nil, "", said("usage: rehearse <folder> <step>; the steps: " + stepNames())
	}
	if _, set := os.LookupEnv(configPathEnv); set {
		return nil, "", said(configPathEnv + " is set")
	}
	step := args[1]
	if steps[step] == nil {
		return nil, "", said("no such step; the steps: " + stepNames())
	}
	if step != "count" && step != "detect" && len(args) > 2 {
		return nil, "", said("the step takes no arguments")
	}
	live, err := askLive()
	if err != nil {
		return nil, "", err
	}
	if err := rightSandbox(args[0], live); err != nil {
		return nil, "", err
	}
	folder, err := checkFolder(args[0], live)
	if err != nil {
		return nil, "", err
	}
	return &rehearsal{folder: folder, dbPath: databaseIn(folder), args: args[2:]}, step, nil
}

func stepNames() string {
	names := make([]string, 0, len(steps))
	for name := range steps {
		names = append(names, name)
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}

// lineCounter counts the writes of a logger, one per line of the log.
type lineCounter struct{ lines int }

func (c *lineCounter) Write(p []byte) (int, error) {
	c.lines++
	return len(p), nil
}

// existingKey gives the openers the key of the copy and of nothing else, and
// never makes one: the tool has no reason to write to the Keychain.
type existingKey struct {
	store  *dbkey.Store
	folder string
}

func (k existingKey) Existing(dir string) ([]byte, error) {
	if dir != k.folder {
		return nil, said("the key of another folder was asked for")
	}
	return k.store.Existing(dir)
}

func (existingKey) ForNew(string) ([]byte, error) {
	return nil, errors.New("a new database was asked for")
}
