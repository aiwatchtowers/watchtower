package agy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"watchtower/internal/ai"
	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/fsutil"
	"watchtower/internal/harness"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/llmusage"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// The LLM transport (spec 2026-12-13-agy-harness-design): `agy acp` on
// a private root of its own (private_root.go). A background call is one
// process with one session and one prompt, killed with its process group when
// the call returns; a chat can keep its own process (Client.KeepSession). So a
// crash or a restart of this process loses only what ran, and the next call
// starts anew.
//
// The sign-in is not asked first: a signed-out agy says so in session/new,
// before any prompt and without a browser. authenticate, which opens one, is
// never sent.

// The modes a session runs in. "auto" is never one: agy then approves by
// itself.
const batchMode = "plan"

// Tests replace them for an agent with other options or a short wait.
var (
	chatMode = "accept-edits"
	// agentGrace is acpkit.Spec.Grace; 0 is the kit's default.
	agentGrace time.Duration
	// rootMade sees a private root before its folders and files go into it,
	// foldersMade between the two.
	rootMade    = func(*privateRoot) {}
	foldersMade = func(*privateRoot) {}
	// writeFile writes one of the root's files.
	writeFile = (*os.File).WriteString
)

var errNoBinary = errors.New("Antigravity CLI was not found: install it or set its path in Settings") //nolint:staticcheck // ST1005: starts with the product name

// turnRequest is one call.
type turnRequest struct {
	env     harness.Env
	base    []string // the environment to start from; nil = this process's
	model   string   // as `agy models` lists it (splitModel); "" = agy's default
	system  string
	user    string
	replay  string // the chat so far, ahead of user in a new session only
	images  []string
	mcp     []acpkit.MCPServer // ours or none
	folder  bool               // mcp is the folder tools' server, which must live to the turn's end
	chat    bool
	workDir string // where the agent's empty folder goes; "" = the temp folder

	maxTurns int // the model turns the call may have (turnMarker); 0 = no limit
}

// turnMarker reports whether a usage_update stands for a model response: agy
// sends one with the turn's usage for each, behind its text and ahead of its
// tools (capture acp_prompt_mcp_turn). The one ahead of the first response, and
// that of a turn agy cannot run, have none. A version without turn usage is
// counted by the stream (acpkit.TurnLimit).
func turnMarker(update json.RawMessage) bool { return updateUsage(update) != nil }

func (r turnRequest) baseEnv() []string {
	if r.base == nil {
		return os.Environ()
	}
	return r.base
}

// turnResult is what is known of a turn, also of a failed one.
type turnResult struct {
	prompted bool   // some of the prompt was sent: the turn counts
	model    string // as the caller asked for it, else the one agy named
	tokens   *llmusage.Tokens
	notRun   bool // agy could not run the turn (executorFailure): no tokens to estimate
}

// agent is one agy process with one session. It serves one call, or one chat
// (Client.KeepSession), never two.
type agent struct {
	conn    *acpkit.Conn
	session *acpkit.Session
	guard   *toolGuard
	consent []string    // the origin its process was started for
	request turnRequest // what it was started with
	ready   string      // the ready file of a folder call's server
	broken  bool        // it gets no other turn: none can run (executorFailure), or its last one was stopped at the turn limit
	release func()
}

// serves reports whether the process may run r in ctx: only with the origin,
// the servers and the caller's environment (turnRequest.base) that it was
// started with. A change of this process's own environment is not seen.
func (a *agent) serves(ctx context.Context, r turnRequest) bool {
	return slices.Equal(a.consent, aiconsent.ChildEnv(ctx)) &&
		slices.Equal(a.request.base, r.base) && reflect.DeepEqual(a.request.mcp, r.mcp)
}

// usable reports whether another turn can run on the agent.
func (a *agent) usable() bool { return a.conn.Alive() && a.guard.err() == nil && !a.broken }

// open starts an agent for r. Every way to refuse a call before it costs
// anything is here: the caller has sent no prompt when it fails.
func open(ctx context.Context, r turnRequest) (_ *agent, err error) {
	if err := ctx.Err(); err != nil {
		return nil, typeFailure(err, r.model)
	}
	bin, _ := setup{}.Binary(r.env)
	if bin == "" {
		return nil, failure(providers.Transport, errNoBinary)
	}
	base := r.baseEnv()
	root, err := newPrivateRoot(base)
	if err != nil {
		return nil, isolationError(r.chat, err)
	}
	rootMade(root)
	if err := root.writeConfig(len(r.mcp) > 0); err != nil {
		root.remove()
		return nil, isolationError(r.chat, err)
	}
	dir, remove, err := callFolder(r.workDir)
	if err != nil {
		root.remove()
		return nil, typeFailure(fmt.Errorf("creating the call's folder: %w", err), r.model)
	}
	// The process may outlive ctx: a chat's waits for the next turn. ctx ends
	// only the start.
	life, kill := context.WithCancel(context.WithoutCancel(ctx))
	a := &agent{
		consent: aiconsent.ChildEnv(ctx), request: r, release: func() { kill(); remove(); root.remove() },
		guard: newToolGuard(len(r.mcp) > 0, root.path, kill),
	}
	defer func() {
		if err != nil {
			a.end()
		}
	}()
	servers := r.mcp
	if r.folder { // on a copy: the turns of a request share its arguments
		a.ready = filepath.Join(filepath.Dir(dir), "mcp-ready")
		servers = slices.Clone(r.mcp)
		servers[0].Args = append(slices.Clone(servers[0].Args), "--ready-file", a.ready)
	}
	started := context.AfterFunc(ctx, kill)
	a.conn, err = acpkit.Start(life, acpkit.Spec{
		Argv: append([]string{bin, "acp"}, root.flags()...), Env: callEnv(ctx, base), Dir: dir,
		MCPServers: servers, Gate: a.guard, Tools: a.guard.allows, Grace: agentGrace,
	})
	started()
	if ctx.Err() != nil {
		return nil, typeFailure(ctx.Err(), r.model)
	}
	if err != nil {
		return nil, typeFailure(err, r.model)
	}
	opts := map[string]string{"mode": batchMode}
	if r.chat {
		opts["mode"] = chatMode
	}
	model, level := splitModel(r.model)
	if model != "" {
		opts["model"] = model
	}
	if level != "" {
		opts["thought_level"] = level
	}
	// The kit fails when agy does not offer an option or does not take it, so
	// no prompt runs in another mode or on another model.
	a.session, err = a.conn.NewSession(ctx, dir, nil, opts)
	if err != nil {
		return nil, typeFailure(err, r.model)
	}
	return a, nil
}

// end kills the process group, and then removes the agent's folder and its
// private root, the conversation with it.
func (a *agent) end() {
	if a.conn != nil {
		_ = a.conn.Close()
	}
	a.release()
}

// prompt runs one turn and sends its answer to out, which stays open.
func (a *agent) prompt(ctx context.Context, blocks []acpkit.ContentBlock, out chan<- ai.StreamChunk) (turnResult, error) {
	answer, err := a.session.Prompt(ctx, blocks, out)
	// The caller's own model string goes into a failure, "" too: the router
	// compares it with what it asked for. The session's is for the ledger only.
	asked := a.request.model
	res := turnResult{prompted: answer.Sent, model: asked, tokens: readUsage(answer.Usage, answer.UsageUpdate)}
	if res.model == "" {
		res.model = a.session.Model
	}
	if err != nil {
		if res.prompted && errors.Is(err, acpkit.ErrCleanExit) { // before it, a crash as any other
			return res, failure(providers.InvalidOutput, logredact.Errorf(
				"Antigravity CLI ended without finishing its answer: %s", logredact.Text(err.Error())))
		}
		return res, typeFailure(err, asked)
	}
	return res, stopError(answer.StopReason)
}

// stopError is the failure of a turn that ended with a reason other than its
// own end; the kit reports those without an error.
func stopError(reason string) error {
	category := providers.InvalidOutput
	switch reason {
	case "end_turn":
		return nil
	case "cancelled":
		category = providers.Cancelled
	case "refusal":
		category = providers.Policy
	case "max_turn_requests":
		category = providers.Budget
	}
	return failure(category, logredact.Errorf("Antigravity CLI stopped before the end of its answer: %s", logredact.Text(reason)))
}

// promptBlocks is the prompt: the system prompt ahead of the request, since
// ACP has no place of its own for it, then the images. The text never starts
// with "/", which names one of agy's own commands.
func promptBlocks(system, user string, images []string) ([]acpkit.ContentBlock, error) {
	text := "Request:\n\n" + user
	if system != "" {
		text = "Instructions:\n\n" + system + "\n\n" + text
	}
	blocks := []acpkit.ContentBlock{{Text: text}}
	for _, path := range images {
		data, err := digest.ReadImageFile(path)
		if err != nil {
			return nil, failure(providers.Capability, err)
		}
		mime := http.DetectContentType(data)
		if !strings.HasPrefix(mime, "image/") {
			return nil, failure(providers.Capability, errors.New("the attached file is no image Antigravity CLI can read"))
		}
		blocks = append(blocks, acpkit.ContentBlock{Data: data, MIMEType: mime})
	}
	return blocks, nil
}

// answer collects a turn's text.
type answer struct {
	all   strings.Builder // everything, for the estimate
	last  strings.Builder // since the last tool step: the final answer
	tools bool            // a tool step was shown
}

func (a *answer) add(c ai.StreamChunk) {
	if c.ToolBoundary {
		a.last.Reset()
	}
	a.tools = a.tools || c.Tool != nil
	a.all.WriteString(c.Text)
	a.last.WriteString(c.Text)
}

// executorFailure is ahead of what agy 1.5.30 says when it cannot run a turn at
// all, for one because of a tool name it does not know in the agent file. It
// sends that as the answer, with end_turn and without a usage (capture
// acp_executor_failure).
const executorFailure = "\u26a0 failed to construct executor:"

// maxOpening is how much of a turn an opening holds back, each chunk counted as
// a byte more. The captured failure has under 200 bytes.
const maxOpening = 4 << 10

// opening holds back the start of a turn while it can be an executorFailure.
// The missing usage, which tells that from an answer with the same words, is
// known at the turn's end only. A longer text is an answer.
type opening struct {
	held []ai.StreamChunk
	text strings.Builder // of held
	past bool            // the turn starts in another way, or its start was released
}

func (o *opening) pass(c ai.StreamChunk, show func(ai.StreamChunk)) {
	if !o.past && c.Tool == nil && !c.ToolBoundary && o.text.Len()+len(c.Text)+len(o.held) < maxOpening {
		o.held = append(o.held, c)
		o.text.WriteString(c.Text)
		said := strings.TrimLeft(o.text.String(), "\n")
		if strings.HasPrefix(executorFailure, said) || strings.HasPrefix(said, executorFailure) {
			return
		}
		o.release(show)
		return
	}
	o.release(show)
	show(c)
}

// release shows what is held; the rest of the turn is not held any more.
func (o *opening) release(show func(ai.StreamChunk)) {
	o.past = true
	for _, c := range o.held {
		show(c)
	}
	o.held = nil
	o.text.Reset()
}

// failed reports whether all of the turn's text is held and is the failure's.
func (o *opening) failed() bool {
	return !o.past && strings.HasPrefix(strings.TrimLeft(o.text.String(), "\n"), executorFailure)
}

// turn is one settled turn on a, with what the guard shows of each chunk given
// to each, from one goroutine. What the guard refused is the turn's failure,
// also when the answer came before the kill. An executor failure is held back
// from each and is no answer; its row has no tokens, because agy counted none
// and no model got the prompt as far as is known. A turn that failed in another
// way behind the same words, a cancelled one say, is estimated as any.
//
// A turn past r.maxTurns is cancelled and fails, also when agy was done before
// the cancel reached it. The last response's text may have been shown by then:
// its marker comes behind it. A refusal of the guard stays the failure, also
// one behind the limit. A step that the kit refuses without the guard (a tool
// without a name) ends the agent there too, but the failure is mostly the
// limit: once we cancelled, the kit's error is that of our cancel. The agent
// gets no other turn, so nothing that the stopped one still sends can reach one.
func (a *agent) turn(ctx context.Context, r turnRequest, start time.Time, blocks []acpkit.ContentBlock, toolsAreAnAnswer bool, each func(ai.StreamChunk)) (string, turnResult, llmusage.Tokens, error) {
	var got answer
	limit, over := acpkit.TurnLimit{Max: r.maxTurns, Marker: turnMarker}, false
	limited, stop := context.WithCancel(ctx)
	defer stop()
	show := func(c ai.StreamChunk) {
		if over {
			return
		}
		got.add(c)
		each(c)
	}
	var first opening
	// Steps and chunks go to one goroutine in the order they came.
	chunks, steps := make(chan ai.StreamChunk), make(chan acpkit.Step)
	a.session.Watch = nil // a kept session has that of the call before
	if r.maxTurns > 0 {
		a.session.Watch = func(s acpkit.Step) {
			select {
			case steps <- s:
			case <-limited.Done(): // nothing is counted any more
			}
		}
	}
	var reader sync.WaitGroup
	reader.Go(func() {
		for {
			select {
			case s := <-steps:
				if over = over || limit.Passed(s); over {
					stop()
				}
			case c, ok := <-chunks:
				if !ok {
					return
				}
				for _, c := range a.guard.pass(c) { // past the limit too: it may refuse
					first.pass(c, show)
				}
			}
		}
	})
	res, err := a.prompt(limited, blocks, chunks)
	close(chunks)
	reader.Wait()
	if first.failed() && res.tokens == nil {
		a.broken = true
		if err == nil {
			res.notRun = true
			err = failure(providers.Capability, logredact.Errorf(
				"Antigravity CLI could not start its agent, so it did not run this call: %s", logredact.Text(first.text.String())))
		}
	} else {
		first.release(show)
	}
	if over {
		a.broken = true
		if !errors.Is(err, acpkit.ErrToolRefused) {
			err = failure(providers.Budget, fmt.Errorf("stopped after %d model turns", r.maxTurns))
		}
	}
	if refused := a.guard.err(); refused != nil {
		err = refused
	}
	// While agy still runs: its server ends with it. What failed the turn first
	// stays its failure, and settle calls an answer empty only behind this.
	if err == nil && r.folder {
		err = toolsFailure(acpkit.ToolServerAlive(a.ready))
	}
	return settle(ctx, r, start, res, &got, toolsAreAnAnswer, err)
}

// oneShot is one whole call on an agent of its own.
func oneShot(ctx context.Context, r turnRequest, toolsAreAnAnswer bool, each func(ai.StreamChunk)) (string, turnResult, llmusage.Tokens, error) {
	start := time.Now()
	r.user = r.replay + r.user
	blocks, err := promptBlocks(r.system, r.user, r.images)
	if err != nil {
		return settle(ctx, r, start, turnResult{}, &answer{}, toolsAreAnAnswer, err)
	}
	a, err := open(ctx, r)
	if err != nil {
		return settle(ctx, r, start, turnResult{}, &answer{}, toolsAreAnAnswer, err)
	}
	defer a.end()
	return a.turn(ctx, r, start, blocks, toolsAreAnAnswer, each)
}

// settle ends every call, also one that never reached a model: the final
// text, the host's status, the ledger row, the error for the caller.
// toolsAreAnAnswer: a turn that shows only tool steps is no empty one. The host
// is told before the row is written, so a slow write past the call's deadline
// does not make a refusal look cut.
func settle(ctx context.Context, r turnRequest, start time.Time, res turnResult, got *answer, toolsAreAnAnswer bool, err error) (string, turnResult, llmusage.Tokens, error) {
	text := strings.TrimSpace(got.last.String())
	if err == nil && text == "" && (!toolsAreAnAnswer || !got.tools) {
		err = failure(providers.InvalidOutput, errors.New("Antigravity CLI returned an empty result")) //nolint:staticcheck // ST1005: starts with the product name
	}
	if err == nil {
		providers.NoteHostOutcome(string(ID), nil)
	} else {
		providers.NoteHostCall(ctx, string(ID), err)
	}
	tokens := recordTurn(ctx, start, res, r.system+r.user, got.all.String(), err == nil)
	if err != nil {
		return "", res, tokens, providers.ContextFailure(string(ID), ctx, err)
	}
	return text, res, tokens, nil
}

// Generator is agy for the background pipelines: no tools and no sessions.
type Generator struct {
	env           harness.Env
	light, strong string
}

// NewGenerator is a Generator on cfg's binary. It starts nothing yet.
func NewGenerator(light, strong string, cfg *config.Config) *Generator {
	return &Generator{env: harness.Env{Config: cfg}, light: light, strong: strong}
}

func (g *Generator) request(ctx context.Context, system, user string) turnRequest {
	model := g.strong
	if digest.TierForContext(ctx) == digest.TierLight {
		model = g.light
	}
	return turnRequest{env: g.env, model: model, system: system, user: user}
}

// Generate implements digest.Generator. No later call can go on in its
// session, so the session id is empty.
func (g *Generator) Generate(ctx context.Context, systemPrompt, userMessage, _ string) (string, *digest.Usage, string, error) {
	text, usage, err := generate(ctx, g.request(ctx, systemPrompt, userMessage))
	return text, usage, "", err
}

// GenerateWithImage is Generate with one image, with the call's folder under
// the digest.WithWorkDir root.
func (g *Generator) GenerateWithImage(ctx context.Context, systemPrompt, userMessage, imagePath, _ string) (string, *digest.Usage, error) {
	root, ok := digest.WorkDirFromContext(ctx)
	if !ok {
		return "", nil, errors.New("image call without a work directory (digest.WithWorkDir)")
	}
	if err := fsutil.MakePrivateDir(root); err != nil {
		return "", nil, fmt.Errorf("creating the media work root: %w", err)
	}
	r := g.request(ctx, systemPrompt, userMessage)
	r.images, r.workDir = []string{imagePath}, root
	return generate(ctx, r)
}

func generate(ctx context.Context, r turnRequest) (string, *digest.Usage, error) {
	text, res, tokens, err := oneShot(ctx, r, false, func(ai.StreamChunk) {})
	if err != nil {
		return "", nil, err
	}
	return text, &digest.Usage{Model: res.model, Tokens: tokens}, nil
}

// InvocationProfile identifies text generation as an isolated batch call.
func (g *Generator) InvocationProfile() providers.InvocationProfile { return providers.BatchText }
