package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/browserwire"
	"watchtower/internal/db"
)

// BrowserRequestTool asks the owner to let the calling session or chat
// browse sites (docs/features/agent-browser-request.md).
const BrowserRequestTool = "browser_request"

// BrowserDeps is what browser_request needs from its process.
type BrowserDeps struct {
	// Dial reaches the Desktop's browser socket; nil = browserwire.Dial.
	Dial func(ctx context.Context, sock string, h browserwire.Hello) (*browserwire.Client, error)
	// ChatWait is how long a chat's card waits for the owner
	// (chat.GateApprovalTimeout); zero expires it at once.
	ChatWait time.Duration
	// Chats offers the tool on main too. The caller sets it for the big chat
	// only (agentbrowser.BigChat), and only for a Claude one, which has the
	// shell the browser's verbs run in.
	Chats bool
	// Bin is the watchtower binary the `allowed` answer names; "" names none.
	Bin string
	// WithAsker is agentbrowser.CardChat's.
	WithAsker func(reason, description string) string

	clock func(ctx context.Context, d time.Duration) error // tests
}

type browserRequestArgs struct {
	Hosts  []string `json:"hosts" jsonschema:"every site you still need, such as example.com"`
	Reason string   `json:"reason" jsonschema:"what you need them for; the owner reads it"`
}

// NewBrowserRequest blocks until the owner answered or the wait is over. It
// is a read: what it files is the question itself, so there is no proposal
// to approve before it and no trust to grant.
func NewBrowserRequest(deps BrowserDeps) *Tool {
	surfaces := []string{WorkbenchSurface}
	if deps.Chats {
		surfaces = append(surfaces, "main")
	}
	return &Tool{
		Name: BrowserRequestTool,
		Description: "Ask the owner to let you use the agent browser (`watchtower browser`) on these sites, and wait for " +
			"the answer. A new grant replaces the old one: list every site you still need. \"waits for the owner\": " +
			"do other work, then call again.",
		InputSchema: mustSchema[browserRequestArgs](BrowserRequestTool),
		Access:      AccessRead,
		Surfaces:    surfaces,

		WaitsForOwner: true,
		Execute: func(ctx context.Context, d *db.DB, call Call) (any, error) {
			b := call.Binding
			if !slices.Contains(surfaces, b.Surface) {
				return nil, &ValidationError{Msg: fmt.Sprintf("%s is not available on the %s surface", BrowserRequestTool, b.Surface)}
			}
			if b.Surface != WorkbenchSurface && !agentbrowser.BigChat(b.Surface, b.ContextType) {
				return nil, &ValidationError{Msg: agentbrowser.MsgBigChatOnly}
			}
			var a browserRequestArgs
			if err := decodeStrict(call.Args, &a); err != nil {
				return nil, err
			}
			text, err := requestBrowser(ctx, d, deps, b, a)
			var we *browserwire.Error
			if errors.As(err, &we) { // worded for the agent
				return nil, &ValidationError{Msg: we.Message}
			}
			if err != nil {
				return nil, err
			}
			return text, nil
		},
	}
}

func requestBrowser(ctx context.Context, d *db.DB, deps BrowserDeps, b Binding, a browserRequestArgs) (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("reading the working folder: %w", err)
	}
	key, err := browserKey(ctx, d, b, cwd)
	if err != nil {
		return "", err
	}
	return agentbrowser.Request(ctx, agentbrowser.RequestDeps{
		Deps:     agentbrowser.Deps{DB: d, Dial: deps.Dial, Cwd: cwd, PID: os.Getpid()},
		Clock:    deps.clock,
		ChatWait: deps.ChatWait,
		Chat: agentbrowser.CardChat{Surface: b.Surface, TurnID: b.TurnID,
			ToolUseID: b.ToolUseID, WithAsker: deps.WithAsker},
		Bin: deps.Bin,
	}, key, a.Hosts, a.Reason)
}

// browserKey is whose browser the call is about: the bound conversation's,
// never the terminal session the app was started from, or the terminal
// session this server runs in.
func browserKey(ctx context.Context, d *db.DB, b Binding, cwd string) (string, error) {
	if b.Surface == WorkbenchSurface {
		key, workbench, err := agentbrowser.ResolveKey(ctx, d, os.Getenv, cwd)
		if err != nil {
			return "", err
		}
		if b.WorkbenchID == 0 || workbench != b.WorkbenchID { // DEV-06: never another workbench's ask
			return "", &ValidationError{Msg: BrowserRequestTool + " works only inside a session of this workbench"}
		}
		return key, nil
	}
	if b.ConversationID <= 0 {
		return "", &ValidationError{Msg: agentbrowser.MsgNoIdentity}
	}
	return agentbrowser.ChatKey(d, b.ConversationID)
}

type browserCardArgs struct {
	Hosts       []string `json:"hosts"`
	Reason      string   `json:"reason"`
	InstanceKey string   `json:"instance_key"`
}

// NewBrowserGrantCard is a chat's browser_request card.
func NewBrowserGrantCard() *Tool {
	return browserCard(db.BrowserGrantCardTool, "Let this chat browse the sites on the card. Filed by browser_request.")
}

// NewBrowserSigninCard is a chat's sign-in card.
func NewBrowserSigninCard() *Tool {
	return browserCard(db.BrowserSigninCardTool, "Sign in to a site in this chat's browser. Filed by `watchtower browser login`.")
}

// browserCard is a card only internal/agentbrowser files (OwnerCard). The
// approve carries the owner's option into the args; the verb or the request
// that waits reads it from there, so there is nothing to execute.
func browserCard(name, description string) *Tool {
	return &Tool{
		Name:        name,
		Description: description,
		InputSchema: mustWriteSchema[browserCardArgs](name),
		Access:      AccessWrite,
		AlwaysAsk:   true,
		OwnerCard:   true,
		Surfaces:    []string{"main"},
		Validate: func(context.Context, *db.DB, json.RawMessage) error {
			return &ValidationError{Msg: name + " is filed by Watchtower only"}
		},
		Revise: func(_ context.Context, _ *db.DB, stored, patch json.RawMessage) (json.RawMessage, error) {
			args, err := agentbrowser.AnswerCard(name, stored, patch)
			if err != nil {
				return nil, &ValidationError{Msg: err.Error()}
			}
			return args, nil
		},
		Ready: func(args json.RawMessage) error {
			if err := agentbrowser.CardAnswered(name, args); err != nil {
				return &ValidationError{Msg: err.Error()}
			}
			return nil
		},
		Execute: func(context.Context, *db.DB, Call) (any, error) {
			return map[string]string{"answer": "recorded"}, nil
		},
	}
}
