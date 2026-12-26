package cmd

import (
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"watchtower/internal/ai"
	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/localonly"
	"watchtower/internal/tools"
)

// On This Mac Only (ai.local_only) for the chats and `ask`: they run on cloud
// models, so a ticked source is read neither through the owner's connectors nor
// by a question over the whole database. What the raw text of a source is, and
// the agent-run commands: local_only_guard.go.

// currentLocalOnly is the setting as the file has it now, for processes that
// outlive a change of it. Where the file does not say (config.ReadLocalOnly's rule),
// every source is kept on this Mac.
func currentLocalOnly() config.LocalOnlyConfig {
	setting, _ := readCurrentLocalOnly()
	return setting
}

// localOnlyUnread is the read error logged last, "" after a good read. The
// setting is read for every turn and call, so one trouble is one line.
var localOnlyUnread atomic.Value

// readCurrentLocalOnly is currentLocalOnly with the read error, for a caller
// that tells somebody why everything is kept.
func readCurrentLocalOnly() (config.LocalOnlyConfig, error) {
	ai, err := localOnlySettings()
	if err != nil {
		if localOnlyUnread.Swap(err.Error()) != err.Error() {
			log.Printf("On This Mac Only: every source is kept on this Mac: %v", err)
		}
		return config.LocalOnlyConfig{Enabled: true, Sources: tools.AllLocalSources()}, err
	}
	localOnlyUnread.Store("")
	return ai.LocalOnly, nil
}

// whyKept is refusal with the reason in front when err says that the setting
// cannot be read: the owner may have ticked nothing.
func whyKept(refusal string, err error) string {
	if err == nil {
		return refusal
	}
	return localonly.SettingsUnread.Text() + ". " + refusal
}

// tickedSources are the sources rule keeps on this Mac, in display order.
func tickedSources(rule config.LocalOnlyConfig) []string {
	var ticked []string
	for _, s := range tools.AllLocalSources() {
		if rule.Covers(s) {
			ticked = append(ticked, s)
		}
	}
	return ticked
}

// withCurrentLocalOnly is cfg with the setting read anew.
func withCurrentLocalOnly(cfg *config.Config) *config.Config {
	noteLocalOnly(localOnlyPath(), cfg.AI.LocalOnly)
	fresh := *cfg
	fresh.AI.LocalOnly = currentLocalOnly()
	return &fresh
}

// keptConnectors describes the claude.ai connectors that read a source: names
// are claude.ai's own, server and tool are the lower-case fragments that give
// away the same source under another name ("Slack (Acme)") or behind a connector
// that bridges several apps ("slack_find_message").
var keptConnectors = []struct {
	source              string
	names, server, tool []string
}{
	{config.LocalOnlySlack, []string{"Slack"}, []string{"slack"}, []string{"slack"}},
	{config.LocalOnlyEmail, []string{"Gmail", "Outlook", "Microsoft 365"},
		[]string{"mail", "outlook", "microsoft 365", "office 365", "m365", "o365", "microsoft exchange", "exchange online", "imap"},
		[]string{"gmail", "outlook", "imap"}},
}

// keptConnectorSource is the ticked source a connector reads, judged by its
// name and, when given, by the called tool's; "" for none.
func keptConnectorSource(rule config.LocalOnlyConfig, server, tool string) string {
	has := func(name string, fragments []string) bool {
		name = strings.NewReplacer("_", " ", "-", " ").Replace(strings.ToLower(name))
		return slices.ContainsFunc(fragments, func(f string) bool { return strings.Contains(name, f) })
	}
	for _, k := range keptConnectors {
		if rule.Covers(k.source) && (has(server, k.server) || has(tool, k.tool)) {
			return k.source
		}
	}
	return ""
}

// effectiveDisabledConnectors is the claude.ai connectors a chat must not have:
// the ones the owner switched off, and those that read a source kept on this
// Mac — by claude.ai's names and by the account's own (known). With nothing
// ticked it is the owner's list itself.
func effectiveDisabledConnectors(cfg *config.Config, known ...chat.MCPServerStatus) []string {
	out := slices.Clip(cfg.AI.ClaudeAI.DisabledConnectors)
	add := func(name string) {
		for token := range chat.DisabledConnectorTokens([]string{name}) {
			if !chat.DisabledConnectorTokens(out)[token] {
				out = append(out, name)
			}
		}
	}
	for _, k := range keptConnectors {
		if cfg.AI.LocalOnly.Covers(k.source) {
			for _, name := range k.names {
				add(name)
			}
		}
	}
	for _, s := range known {
		if keptConnectorSource(cfg.AI.LocalOnly, s.Name, "") != "" {
			add(s.Name)
		}
	}
	return out
}

// keptConnectorRefusal is the gate's answer to a call that would read a ticked
// source, "" when the call is not one. It judges the call itself, so a connector
// the account got after the session started is refused too.
func keptConnectorRefusal(rule config.LocalOnlyConfig) func(server, tool string) string {
	return func(server, tool string) string {
		source := keptConnectorSource(rule, server, tool)
		if source == "" {
			return ""
		}
		_, err := readCurrentLocalOnly()
		return whyKept(tools.KeptOnThisMac(source), err)
	}
}

// localOnlyBackend is one chat session's backend that follows the setting: each
// turn reads it, and when other sources are ticked than the backend was built
// for, the turn goes to a new one. A warm child cannot be corrected in place:
// its prompt and its connectors are fixed when it starts. The new child gets the
// chat's history by the usual replay.
type localOnlyBackend struct {
	build func(context.Context, config.LocalOnlyConfig) (chat.Backend, error)
	// beforeTurn, when set, runs before each turn with the setting it follows
	// and answers the turn as its model may read it, with the context to run it
	// with.
	beforeTurn func(context.Context, config.LocalOnlyConfig, chat.Command, func(chat.Event)) (context.Context, chat.Command)

	mu        sync.Mutex
	inner     chat.Backend // nil between a close and a successful rebuild
	ticked    []string     // what inner was built for
	closed    bool
	cancelled bool // a Stop the running turn has not seen yet
}

func newLocalOnlyBackend(ctx context.Context, build func(context.Context, config.LocalOnlyConfig) (chat.Backend, error)) (*localOnlyBackend, error) {
	rule := currentLocalOnly()
	inner, err := build(ctx, rule)
	if err != nil {
		return nil, err
	}
	return &localOnlyBackend{build: build, inner: inner, ticked: tickedSources(rule)}, nil
}

func (b *localOnlyBackend) current() chat.Backend {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.inner
}

func (b *localOnlyBackend) Start(ctx context.Context) (string, error) { return b.current().Start(ctx) }

func (b *localOnlyBackend) Turn(ctx context.Context, c chat.Command, emit func(chat.Event)) error {
	defer func() {
		b.mu.Lock()
		b.cancelled = false
		b.mu.Unlock()
	}()
	rule := currentLocalOnly()
	inner, err := b.follow(ctx, rule)
	if err != nil {
		return err
	}
	if b.beforeTurn != nil {
		ctx, c = b.beforeTurn(ctx, rule, c, emit)
	}
	return inner.Turn(ctx, c, emit)
}

// follow returns the backend for rule, replacing the present one when it was
// built for other sources. The old one is closed first, whatever comes after:
// a failed rebuild fails the turn and never falls back to it.
func (b *localOnlyBackend) follow(ctx context.Context, rule config.LocalOnlyConfig) (chat.Backend, error) {
	ticked := tickedSources(rule)
	b.mu.Lock()
	old := b.inner
	if b.closed {
		b.mu.Unlock()
		return nil, errChatSessionClosed
	}
	if old != nil && slices.Equal(ticked, b.ticked) {
		b.mu.Unlock()
		return old, nil
	}
	b.inner = nil
	b.mu.Unlock()
	if old != nil {
		if err := old.Close(); err != nil {
			return nil, err
		}
	}

	// Built outside the lock: a Stop must not wait for it.
	next, err := b.build(ctx, rule)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	switch {
	case b.closed:
		err = errChatSessionClosed
	case b.cancelled:
		err = context.Canceled
	default:
		// Before Start, so that a Close from here on reaches it.
		b.inner, b.ticked = next, ticked
	}
	b.mu.Unlock()
	if err != nil {
		return nil, errors.Join(err, next.Close())
	}
	if _, err := next.Start(ctx); err != nil {
		b.mu.Lock()
		b.inner = nil
		b.mu.Unlock()
		return nil, errors.Join(err, next.Close())
	}
	return next, nil
}

var errChatSessionClosed = errors.New("chat session closed")

func (b *localOnlyBackend) Cancel() error {
	b.mu.Lock()
	b.cancelled = true
	inner := b.inner
	b.mu.Unlock()
	if inner == nil {
		return nil
	}
	return inner.Cancel()
}

func (b *localOnlyBackend) Close() error {
	b.mu.Lock()
	b.closed = true
	inner := b.inner
	b.mu.Unlock()
	if inner == nil {
		return nil
	}
	return inner.Close()
}

// refuseWholeDatabaseAI refuses `ask` and the REPL while a source is ticked:
// they give a cloud model the whole database to query, raw text included.
func refuseWholeDatabaseAI(rule config.LocalOnlyConfig) error {
	ticked := tickedSources(rule)
	if len(ticked) == 0 {
		return nil
	}
	return errors.New(tools.KeptOnThisMac(ticked...) + " Ask in the chat in the Watchtower app instead.")
}

// wholeDatabaseRefusal is refuseWholeDatabaseAI by the setting as it is now. cfg
// is the config the command has loaded, nil when it has none at hand.
func wholeDatabaseRefusal(cfg *config.Config) error {
	if cfg != nil {
		noteLocalOnly(localOnlyPath(), cfg.AI.LocalOnly)
	}
	rule, unread := readCurrentLocalOnly()
	if err := refuseWholeDatabaseAI(rule); err != nil {
		return errors.New(whyKept(err.Error(), unread))
	}
	return nil
}

// wholeDatabaseProvider asks wholeDatabaseRefusal before every call: the REPL
// stays open while the owner changes the setting.
type wholeDatabaseProvider struct{ inner ai.Provider }

func (p wholeDatabaseProvider) Query(ctx context.Context, systemPrompt, userMessage, sessionID string) (<-chan ai.StreamChunk, <-chan error, <-chan string) {
	if err := wholeDatabaseRefusal(nil); err != nil {
		return newRefusedProvider(err).Query(ctx, systemPrompt, userMessage, sessionID)
	}
	return p.inner.Query(ctx, systemPrompt, userMessage, sessionID)
}

func (p wholeDatabaseProvider) QuerySync(ctx context.Context, systemPrompt, userMessage, sessionID string) (string, *ai.Usage, error) {
	if err := wholeDatabaseRefusal(nil); err != nil {
		return "", nil, err
	}
	return p.inner.QuerySync(ctx, systemPrompt, userMessage, sessionID)
}
