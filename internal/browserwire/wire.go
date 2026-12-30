// Package browserwire is the socket protocol between the `watchtower
// browser` CLI and the Watchtower app's WebKit agent browser (agent browser
// spec §3): JSON lines over the Unix socket <workspace db dir>/browser.sock,
// a hello line first, then one request and one response per verb.
//
// The Swift BrowserWire implements the same contract; the lines in
// testdata/*.jsonl pin every shape and both sides decode them. Every struct
// keeps its fields in sorted JSON-key order, so Go's output equals Swift's
// JSONEncoder with .sortedKeys (and .withoutEscapingSlashes) byte for byte.
package browserwire

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// Version is Hello.V. Version 2 brought the owner's question before an eval
// (EvalWait): neither end speaks to the other of version 1, which would run the
// script with no question or give up while the question is open.
const Version = 2

// MaxLine caps one JSON line in either direction, its newline not counted
// (connectwire's limit). A line counts only with its newline: a tail cut by the
// end of the connection is dropped. A result larger than this is written by the
// Desktop into GrantDir and the line carries its path.
const MaxLine = 1 << 20

// HelloTimeout bounds the hello's write and its reply.
const HelloTimeout = 5 * time.Second

// WheelWait is how long the Desktop holds a command that needs the wheel
// while the owner has it, before it answers owner_wheel (spec §8). It comes
// on top of the command's Budget.
const WheelWait = 60 * time.Second

// ConnectWheelWait is WheelWait for a connect run's key (`connect:<run>`).
// Its commands run inside an MCP tool call that ends at
// connectwire.CallTimeout, so the owner_wheel answer has to come well before
// that. The Desktop must hold a connect run's command no longer than this
// (Swift BrowserCommands.wheelWait is the other keys' time):
// testdata/waits.json pins it for both sides.
const ConnectWheelWait = 10 * time.Second

// EvalWait is how long the Desktop waits for the owner to answer the
// question an eval opens ("Run once" or "Do not run") before it takes no
// answer as no. testdata/waits.json pins it for the Swift side too.
const EvalWait = 90 * time.Second

// callSlack is what the client waits past a call's budget: the Desktop
// answers within the budget, the slack covers the socket and the parsing.
const callSlack = 5 * time.Second

// Commands (Request.Cmd).
const (
	CmdEnsure       = "ensure"
	CmdInstallGrant = "install_grant"
	CmdOpen         = "open"
	CmdRead         = "read"
	CmdAct          = "act"
	CmdEval         = "eval"
	CmdScreenshot   = "screenshot"
	CmdLoginOpen    = "login_open"
	CmdLoginState   = "login_state"
	CmdCookies      = "cookies"
	CmdStatus       = "status"
)

// Budget is how long the Desktop may take to answer cmd (spec §3): `open`
// 30 s, every other command 15 s (`act` includes the settle). The wait for
// the wheel is not part of it (WheelWait).
func Budget(cmd string) time.Duration {
	if cmd == CmdOpen {
		return 30 * time.Second
	}
	return 15 * time.Second
}

// wheelWait is how long a command of key may be held for the wheel.
func wheelWait(key string) time.Duration {
	if strings.HasPrefix(key, "connect:") {
		return ConnectWheelWait
	}
	return WheelWait
}

// callTimeout is the client's deadline for one call of key: its budget plus
// 5 s, and the wheel wait before that for the commands that take the wheel,
// so the Desktop's owner_wheel answer arrives before the client gives up. An
// eval waits EvalWait more for the owner's answer to its question.
func callTimeout(key, cmd string) time.Duration {
	d := Budget(cmd) + callSlack
	switch cmd {
	case CmdOpen, CmdAct, CmdLoginOpen:
		d += wheelWait(key)
	case CmdEval:
		d += EvalWait
	}
	return d
}

// SocketPath is the Desktop's browser socket of the workspace whose
// database is dbPath.
func SocketPath(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), "browser.sock")
}

// GrantDir is the folder of one grant's large results and screenshots,
// <db dir>/browser/grant-<id> (mode 0700). The Desktop writes
// screenshots and results over MaxLine there, the CLI the large results that
// came inline; either creates it when missing. The Desktop removes it with
// the grant, and a result the CLI finishes after that end it removes itself.
func GrantDir(dbPath string, grantID int64) string {
	return filepath.Join(filepath.Dir(dbPath), "browser", fmt.Sprintf("grant-%d", grantID))
}

// Hello is the connection's first line, from the CLI: the protocol
// version, the caller's key (`session:<id>`, `chat:<id>` or `connect:<run>`),
// its working folder (the Desktop repeats the identity check) and its pid.
// Token is the secret of a connect run, whose number is not one; the other
// keys never carry it. It goes nowhere but this line.
type Hello struct {
	Cwd   string `json:"cwd"`
	Key   string `json:"key"`
	PID   int    `json:"pid"`
	Token string `json:"token,omitempty"`
	V     int    `json:"v"`
}

// HelloReply answers a Hello: {"ok":true}, or {"ok":false,"error":{…}}
// (bad_hello, unknown_key, off).
type HelloReply struct {
	Error *Error `json:"error,omitempty"`
	OK    bool   `json:"ok"`
}

// Request is one verb.
type Request struct {
	Args json.RawMessage `json:"args"`
	Cmd  string          `json:"cmd"`
	ID   int64           `json:"id"`
}

// Response answers the Request with the same ID: a Result or an Error.
type Response struct {
	Error  *Error          `json:"error,omitempty"`
	ID     int64           `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
}
