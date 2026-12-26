package opencode

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

// The LLM transport (spec 2026-12-13-opencode-harness-design): `opencode acp`
// on Watchtower's own private config (writeCallConfig). A background call is
// one process with one session and one prompt, killed with its process group
// when the call returns; a chat can keep its own process (Client.KeepSession).
// So a crash or a restart of this process loses only what ran, and the next
// call starts anew.
//
// OpenCode stores every session, prompt included, in its own database in the
// data folder, which the private config does not move. A session nobody can
// go on with is deleted there, best effort (agent.end).

// ownProvider is OpenCode's own provider, whose free models anybody gets.
const ownProvider = "opencode/"

// Waits; tests replace them.
var (
	// forgetContext bounds the delete of a session: it is the last thing of a
	// call whose answer is ready.
	forgetContext = func(ctx context.Context) (context.Context, context.CancelFunc) {
		return context.WithTimeout(ctx, 2*time.Second)
	}
	// agentGrace is acpkit.Spec.Grace; 0 is the kit's default.
	agentGrace time.Duration
)

// signIn remembers the config folder with which a transport's owner is signed
// in, so that only the first call asks the CLI, and again when the owner's
// provider definitions change. A "no" is not remembered: signing in is enough
// to go on.
type signIn struct{ ok atomic.Pointer[string] }

// check is the auth or not-installed failure of a call that must not start.
// An unknown state goes on: OpenCode then answers for itself.
func (s *signIn) check(ctx context.Context, e harness.Env) error {
	base, _ := ctx.Value(baseKey{}).(callBase)
	if was := s.ok.Load(); was != nil && *was == base.configDir {
		return nil
	}
	state := setup{}.AuthStatus(ctx, e)
	if err := ctx.Err(); err != nil {
		return typeFailure(err)
	}
	switch state { //nolint:exhaustive // an unknown state is not remembered: the next call asks again
	case harness.AuthSignedOut:
		return failure(providers.Auth, errors.New(signInText)) //nolint:staticcheck // ST1005: a sentence for the owner
	case harness.AuthNotInstalled:
		return errNoBinary()
	case harness.AuthSignedIn:
		s.ok.Store(&base.configDir)
	}
	return nil
}

func errNoBinary() error {
	return failure(providers.Transport, errors.New("OpenCode 2 was not found: install it or set its path in Settings"))
}

// turnRequest is one call.
type turnRequest struct {
	env     harness.Env
	signIn  *signIn
	base    []string        // the environment to start from; nil = this process's
	owner   *ownerProviders // nil = open reads them
	model   string          // "provider/model#variant"; "" = OpenCode's default
	system  string
	user    string
	replay  string // the chat so far, ahead of user in a new session only
	images  []string
	mcp     []acpkit.MCPServer
	gate    acpkit.PermissionGate
	tools   toolSet
	workDir string // where the agent's empty folder goes; "" = the temp folder
	probe   bool   // a connection test: all its files in one throw-away folder, no workspace needed

	maxTurns int // model turns the call may take; 0 = no limit
}

func (r turnRequest) baseEnv() []string {
	if r.base == nil {
		return os.Environ()
	}
	return r.base
}

// configFolder is the private config folder of the call: the workspace's, which
// stays, or a connection test's throw-away one, in which r then also runs.
func (r *turnRequest) configFolder() (dir string, remove func(), err error) {
	if !r.probe {
		dir, err = writeCallConfig(r.env, r.tools, *r.owner)
		return dir, func() {}, err
	}
	root, remove, err := probeFolder()
	if err != nil {
		return "", nil, err
	}
	if dir, err = writeCallConfigIn(filepath.Join(root, "config"), r.tools, *r.owner); err != nil {
		remove()
		return "", nil, err
	}
	if r.workDir == "" {
		r.workDir = root
	}
	return dir, remove, nil
}

// turnResult is what is known of a turn, also of a failed one.
type turnResult struct {
	prompted bool   // some of the prompt was sent: the turn counts
	model    string // the one OpenCode named for the session
	tokens   *llmusage.Tokens
	cost     *float64
}

// agent is one OpenCode process with one session. It serves one call, or one
// chat (Client.KeepSession), never two.
type agent struct {
	conn    *acpkit.Conn
	session *acpkit.Session
	cost    float64     // of the session so far
	consent []string    // the origin its process was started for
	request turnRequest // what it was started with
	release func()
}

// serves reports whether the process may run r in ctx. The consent mark, the
// tools, the gate, the servers, the environment and the owner's provider
// definitions are those it was started with, so any other needs a new one.
func (a *agent) serves(ctx context.Context, r turnRequest) bool {
	was := a.request
	return slices.Equal(a.consent, aiconsent.ChildEnv(ctx)) && was.tools == r.tools && was.gate == r.gate &&
		slices.Equal(was.base, r.base) && reflect.DeepEqual(was.mcp, r.mcp) &&
		reflect.DeepEqual(was.owner, r.owner)
}

// open starts an agent for r. Every way to refuse a call before it costs
// anything is here: the caller has sent no prompt when it fails.
func open(ctx context.Context, r turnRequest) (_ *agent, err error) {
	if err := ctx.Err(); err != nil {
		return nil, typeFailure(err)
	}
	base := r.baseEnv()
	if r.owner == nil {
		owner, err := readOwnerProviders(base)
		if err != nil {
			return nil, err
		}
		r.owner = &owner
	}
	model, variant := splitModel(r.model)
	if err := r.owner.refusalOf(model); err != nil {
		return nil, err
	}
	configDir, removeConfig, err := r.configFolder()
	if err != nil {
		return nil, err
	}
	var a *agent // its end removes the folder, once the process is gone
	defer func() {
		if a == nil {
			removeConfig()
		}
	}()
	ctx = withBase(ctx, base, configDir)
	if err := r.signIn.check(ctx, r.env); err != nil {
		return nil, r.owner.explain(err)
	}
	bin := setup{}.binary(ctx, r.env)
	if err := ctx.Err(); err != nil {
		return nil, typeFailure(err)
	}
	if bin == "" {
		return nil, errNoBinary()
	}
	dir, remove, err := emptyDir(r.workDir)
	if err != nil {
		return nil, typeFailure(fmt.Errorf("creating the call's folder: %w", err))
	}
	// The process may outlive ctx: a cancelled turn is still to be deleted,
	// and a chat's process waits for the next one. ctx ends only the start.
	life, kill := context.WithCancel(context.WithoutCancel(ctx))
	a = &agent{consent: aiconsent.ChildEnv(ctx), request: r, release: func() { kill(); remove(); removeConfig() }}
	defer func() {
		if err != nil {
			a.end(ctx)
		}
	}()
	started := context.AfterFunc(ctx, kill)
	a.conn, err = acpkit.Start(life, acpkit.Spec{
		Argv: []string{bin, "acp"}, Env: callEnv(ctx, base, bin, configDir), Secrets: r.owner.secrets, Dir: dir,
		MCPServers: r.mcp, Gate: r.gate, Tools: allowedTools(r.tools), MustAsk: r.tools == gatedTools, Grace: agentGrace,
	})
	started()
	if ctx.Err() != nil {
		return nil, typeFailure(ctx.Err())
	}
	if err != nil {
		return nil, typeFailure(err)
	}
	opts := map[string]string{}
	if model != "" {
		opts["model"] = model
	}
	if variant != "" {
		opts["effort"] = variant
	}
	// Also with an error, when only an option failed: end then deletes it.
	a.session, err = a.conn.NewSession(ctx, dir, nil, opts)
	if err != nil {
		return nil, r.owner.explain(typeFailure(err))
	}
	if err := r.owner.refusalOf(a.session.Model); err != nil { // OpenCode's own default
		return nil, err
	}
	return a, r.owner.explain(modelRefusal(model, a.session.Model))
}

// modelRefusal is why the session's model may not answer. OpenCode falls back
// to its own free models when no provider reaches it, and Watchtower's prompts
// go to one only when the owner named it.
func modelRefusal(asked, got string) error {
	switch {
	case got == "" || asked != "" && asked != got:
		return failure(providers.Model, errors.New("OpenCode did not say that it uses the chosen model, so nothing was sent to it"))
	case asked == "" && strings.HasPrefix(got, ownProvider):
		return failure(providers.Auth, errors.New(signInText+". Only OpenCode's own free models are here for Watchtower, "+ //nolint:staticcheck // ST1005: sentences for the owner
			"and it uses one only when you choose it in Settings. "+configOnlyText))
	}
	return nil
}

// prompt runs one turn and sends its answer to out, which stays open.
func (a *agent) prompt(ctx context.Context, blocks []acpkit.ContentBlock, out chan<- ai.StreamChunk) (turnResult, error) {
	answer, err := a.session.Prompt(ctx, blocks, out)
	res := turnResult{prompted: answer.Sent, model: a.session.Model, tokens: readUsage(answer.Usage)}
	// ACP counts the cost over the session (l1live A6), a row is one turn.
	if total := readCost(answer.UsageUpdate); total != nil {
		turn := max(*total-a.cost, 0)
		a.cost, res.cost = *total, &turn
	}
	if err != nil {
		if res.prompted {
			return res, typePromptFailure(err)
		}
		return res, typeFailure(err)
	}
	return res, stopError(answer.StopReason)
}

// end is the last of the agent: it asks OpenCode to delete the session, then
// kills the process group. The delete takes the rows; the text can stay in
// OpenCode's database files until OpenCode writes over it (l1live A5). That
// database is OpenCode's: we never checkpoint, vacuum or edit it. A delete that OpenCode
// does not offer, refuses or does not answer changes nothing: the session
// stays in its database, as it does when this process dies before this point.
func (a *agent) end(ctx context.Context) {
	if a.conn != nil {
		if a.session != nil && a.conn.Alive() {
			ctx, cancel := forgetContext(context.WithoutCancel(ctx))
			_ = a.session.Delete(ctx)
			cancel()
		}
		_ = a.conn.Close()
	}
	a.release()
}

// stopError is the failure of a turn that ended with a reason other than its
// own end; the kit reports those without an error.
func stopError(reason string) error {
	category := providers.InvalidOutput
	switch reason {
	case "end_turn":
		return nil
	case "cancelled": // also after a refused permission (capture L0-9)
		category = providers.Cancelled
	case "refusal":
		category = providers.Policy
	}
	return failure(category, logredact.Errorf("OpenCode stopped before the end of its answer: %s", logredact.Text(reason)))
}

// promptBlocks is the prompt: the system prompt ahead of the request, since
// ACP has no place of its own for it, then the images. The text never starts
// with "/", which names one of OpenCode's own commands.
func promptBlocks(system, user string, images []string) ([]acpkit.ContentBlock, error) {
	text := "Request:\n\n" + user
	if system != "" {
		text = "Instructions:\n\n" + system + "\n\n" + text
	}
	blocks := []acpkit.ContentBlock{{Text: text}}
	for _, path := range images {
		if err := digest.CheckImageFile(path); err != nil {
			return nil, failure(providers.Capability, err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, failure(providers.Capability, fmt.Errorf("reading the image: %w", err))
		}
		mime := http.DetectContentType(data)
		if !strings.HasPrefix(mime, "image/") {
			return nil, failure(providers.Capability, errors.New("the attached file is no image OpenCode can read"))
		}
		blocks = append(blocks, acpkit.ContentBlock{Data: data, MIMEType: mime})
	}
	return blocks, nil
}

// turnLimit counts the model turns of a call by its steps; ACP tells none. A
// message and its thoughts carry one id, so an unseen id is a new turn. A tool
// carries none and belongs to the turn that announced it, however late it runs:
// one announced behind a returned tool, with no new id since, is of the next.
// The same holds for a message without an id. OpenCode announces all tools of a
// message before it runs the first, also when the message comes slowly (l1live
// A6, seen with one stub provider only). Known limit: were they announced one
// after the other, each behind the return of the last, they would count as
// more, and the run could stop early. It stops one late only when a tool never
// returned: turns that carry no message id are not counted then.
type turnLimit struct {
	max      int
	turns    int
	seen     map[string]bool // message ids
	named    bool            // the turn has its id
	running  map[string]bool // tools that started and did not return
	returned bool            // a tool of the turn did
}

func (l *turnLimit) next(named bool) {
	l.turns, l.named, l.returned = l.turns+1, named, false
}

// passed counts s and reports whether the call is over its limit.
func (l *turnLimit) passed(s acpkit.Step) bool {
	if l.seen == nil {
		l.seen, l.running = map[string]bool{}, map[string]bool{}
	}
	behind := l.turns == 0 || l.returned && len(l.running) == 0
	switch s.Kind {
	case acpkit.StepMessage:
		id, _, _ := strings.Cut(s.ID, thoughtMark)
		switch {
		case id == "":
			if behind {
				l.next(false)
			}
		case l.seen[id]:
		case l.turns > 0 && !l.named && !l.returned: // the id of the turn that is on
			l.named = true
		default:
			l.next(true)
		}
		l.seen[id] = true
	case acpkit.StepAnnounced:
		if behind {
			l.next(false)
		}
	case acpkit.StepStarted:
		l.running[s.ID] = true
	case acpkit.StepEnded:
		delete(l.running, s.ID)
		l.returned = true
	}
	return l.max > 0 && l.turns > l.max
}

// thoughtMark follows the message's id in the id of its thoughts (captures
// L0-1, L0-8, L0-9).
const thoughtMark = ":reasoning:"

// answer collects a turn's text.
type answer struct {
	all   strings.Builder // everything, for the estimate
	last  strings.Builder // since the last tool step: the final answer
	tools bool            // a tool step ran
}

func (a *answer) add(c ai.StreamChunk) {
	if c.ToolBoundary {
		a.last.Reset()
	}
	a.tools = a.tools || c.Tool != nil || c.ToolBoundary
	a.all.WriteString(c.Text)
	a.last.WriteString(c.Text)
}

// stream is prompt with each chunk given to each and each step to step, both
// from one goroutine and in the order they came.
func (a *agent) stream(ctx context.Context, blocks []acpkit.ContentBlock, step func(acpkit.Step), each func(ai.StreamChunk)) (turnResult, error) {
	chunks, steps := make(chan ai.StreamChunk), make(chan acpkit.Step)
	a.session.Watch = func(s acpkit.Step) {
		select {
		case steps <- s:
		case <-ctx.Done(): // nothing is counted any more
		}
	}
	var reader sync.WaitGroup
	reader.Go(func() {
		for {
			select {
			case s := <-steps:
				step(s)
			case c, ok := <-chunks:
				if !ok {
					return
				}
				each(c)
			}
		}
	})
	res, err := a.prompt(ctx, blocks, chunks)
	close(chunks)
	reader.Wait()
	return res, err
}

// oneShot is one whole call on an agent of its own. The row and the host's
// note come before the delete, so a slow one costs neither.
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
	defer a.end(ctx)
	return a.turn(ctx, r, start, blocks, toolsAreAnAnswer, each)
}

// turn is one settled turn on a. At maxTurns it is cancelled and fails, also
// when OpenCode was done before the cancel reached it.
func (a *agent) turn(ctx context.Context, r turnRequest, start time.Time, blocks []acpkit.ContentBlock, toolsAreAnAnswer bool, each func(ai.StreamChunk)) (string, turnResult, llmusage.Tokens, error) {
	var got answer
	limit, over := turnLimit{max: r.maxTurns}, false
	limited, stop := context.WithCancel(ctx)
	defer stop()
	res, err := a.stream(limited, blocks, func(s acpkit.Step) {
		if over = over || limit.passed(s); over {
			stop()
		}
	}, func(c ai.StreamChunk) {
		if over {
			return
		}
		got.add(c)
		each(c)
	})
	if over {
		err = failure(providers.Budget, fmt.Errorf("stopped after %d model turns", r.maxTurns))
	}
	return settle(ctx, r, start, res, &got, toolsAreAnAnswer, err)
}

// settle ends every call, also one that never reached a model: the final
// text, the host's status, the ledger row, the error for the caller.
// toolsAreAnAnswer: a turn that shows only tool steps is no empty one. The host
// is told before the row is written, so a slow write past the call's deadline
// does not make a refusal look cut.
func settle(ctx context.Context, r turnRequest, start time.Time, res turnResult, got *answer, toolsAreAnAnswer bool, err error) (string, turnResult, llmusage.Tokens, error) {
	text := strings.TrimSpace(got.last.String())
	if err == nil && text == "" && (!toolsAreAnAnswer || !got.tools) {
		err = failure(providers.InvalidOutput, errors.New("OpenCode returned an empty result"))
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

// Generator is OpenCode for the background pipelines: no tools and no
// sessions.
type Generator struct {
	env           harness.Env
	signIn        signIn
	light, strong string
	probe         bool // turnRequest.probe
}

// NewGenerator is a Generator on cfg's binary and workspace. It asks OpenCode
// nothing yet; the first call checks the sign-in.
func NewGenerator(light, strong string, cfg *config.Config) *Generator {
	return &Generator{env: harness.Env{Config: cfg}, light: light, strong: strong}
}

func (g *Generator) request(ctx context.Context, system, user string) turnRequest {
	model := g.strong
	if digest.TierForContext(ctx) == digest.TierLight {
		model = g.light
	}
	return turnRequest{env: g.env, signIn: &g.signIn, model: model, system: system, user: user, probe: g.probe}
}

// Generate implements digest.Generator. The call's session is gone after it,
// so the session id is empty.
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
