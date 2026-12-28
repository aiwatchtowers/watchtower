package localonly

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/providers"
)

const (
	// minContextTokens is the smallest context a local model may run with.
	minContextTokens = 32_000
	// replyTokens is the room a prompt leaves for the reply. A server may cut
	// a longer prompt without an error, so one that does not fit is not sent.
	replyTokens = 8_000

	// loadLimit bounds the check that loads the model.
	loadLimit = 5 * time.Minute
	// callLimit bounds a call, second try included, from taking the lock. It
	// replaces the caller's own deadline, which a normal local call exceeds.
	callLimit = 10 * time.Minute
	// answerLimit bounds the one-word call that asks whether the server works.
	answerLimit = time.Minute

	// probePrompt asks whether the model answers at all. It holds no raw text.
	probePrompt = "Reply with the word OK."
)

// generateLocal runs one call on the local model, or returns a Waiting or an
// ItemError. With the model missing the call may go to the cloud instead
// (sendingOpen). The setting stays the one the call started with, but for the
// last check of such a send.
func (g guard) generateLocal(ctx context.Context, ai config.AIConfig, system, user, session string) (string, *digest.Usage, string, error) {
	if err := ctx.Err(); err != nil {
		return "", nil, "", err
	}
	if digest.CloudPlanned(ctx) {
		if _, open := g.sendingOpen(ctx, ai); !open {
			return "", nil, "", g.waiting(ctx, ModelBack, nil)
		}
	}
	reply, err := g.replyFor(ctx)
	if err != nil {
		return "", nil, "", err
	}
	if err := g.d.Consent(ctx); err != nil {
		return "", nil, "", err
	}
	if err := g.available(ctx, ai.LocalOnly); err != nil {
		return "", nil, "", err
	}
	if err := g.notBusy(ctx); err != nil {
		return "", nil, "", err
	}

	run, stop := untilCancelled(ctx)
	defer stop()
	address := localserver.Registered().ServerAddress(ai)
	c := &localCall{
		guard: g, run: run, ai: ai, reply: reply,
		gen: g.d.NewLocal(address, ai.LocalOnly.Model), system: system, user: user, session: session,
	}
	unlock, waited, err := c.loadAndLock()
	if err != nil {
		return "", nil, "", err
	}
	defer unlock()
	c.waited = waited
	limited, cancel := context.WithTimeout(run, callLimit)
	defer cancel()
	// The wait has no limit, so what was found out before it may no longer hold:
	// the Mac is unplugged, or the server came back with a smaller context.
	if err := g.available(run, ai.LocalOnly); err != nil {
		return "", nil, "", err
	}
	if waited {
		c.loadErr = c.load(limited)
		if c.loadErr == nil {
			// Loading takes minutes when others unloaded the model meanwhile.
			if err := g.available(run, ai.LocalOnly); err != nil {
				return "", nil, "", err
			}
		}
	}
	text, usage, err := c.generate(limited)
	if away := c.missing(err); away != nil {
		return c.send(limited, away)
	}
	return text, usage, "", err
}

// loadAndLock loads the model and takes the call lock (lock). A model may take
// minutes to load, so that comes before the lock: it is not part of the time
// others wait for this call. An owner's action has its place from the start. A
// missing model (loadErr) does not keep a call that may go to the cloud from
// the lock.
func (c *localCall) loadAndLock() (unlock func(), waited bool, err error) {
	done, left, err := c.goFirst(c.run)
	if err != nil {
		return nil, false, err
	}
	defer done()
	c.loadErr = c.load(c.run)
	if c.loadErr != nil && c.missing(c.loadErr) == nil {
		return nil, false, c.loadErr
	}
	return c.lock(c.run, left)
}

// available is a Waiting while the organization or the battery stands in the
// way of any local call.
func (g guard) available(ctx context.Context, setting config.LocalOnlyConfig) error {
	if err := g.d.Allowed(); err != nil {
		return g.waiting(ctx, Policy, err)
	}
	return g.powered(ctx, setting)
}

// powered is a Waiting while the Mac runs on battery and the owner has not
// allowed that. An unknown power source counts as mains: a Mac without a
// battery has none to report.
func (g guard) powered(ctx context.Context, setting config.LocalOnlyConfig) error {
	if setting.OnBattery {
		return nil
	}
	on, err := g.d.OnBattery()
	switch {
	case err != nil:
		if batteryErrLogged.CompareAndSwap(false, true) {
			g.d.Logf("local model: the power source can't be read, so it counts as mains power: %v", err)
		}
	case on:
		return g.waiting(ctx, OnBattery, nil)
	}
	return nil
}

// batteryErrLogged keeps the line about an unreadable power source to one a
// process.
var batteryErrLogged atomic.Bool

// promptTokens is a high estimate, three bytes per token: a prompt full of
// digits, ids and links has fewer than the four of llmusage.EstimateTokens.
func promptTokens(system, user string) int64 { return int64(len(system)+len(user)+2) / 3 }

// replyShape is what the local model must answer with.
type replyShape struct {
	options localserver.CallOptions
	// check, when set, is options.Schema ready to check a reply against.
	check *jsonschema.Resolved
}

// replyFor reads the call's reply shape. A call that needs a schema and has
// none is not run: without one the model can answer with an empty result that
// looks like a good one.
func (g guard) replyFor(ctx context.Context) (replyShape, error) {
	r := replyShape{options: localserver.CallOptions{Reasoning: "none"}}
	tag, _ := digest.SourceFromContext(ctx)
	row, ok := digest.LocalCallFor(tag)
	if !ok {
		return r, nil // an unknown call: free text
	}
	if row.Reasoning {
		r.options.Reasoning = "medium"
	}
	if row.Reply == digest.ReplyText || len(row.Raw) == 0 { // nothing raw: Test's prompt
		return r, nil
	}
	schema := g.d.Schema(tag)
	if schema == nil {
		schema = digest.ReplySchemaFrom(ctx)
	}
	r.options.Schema = schema
	if row.Reply == digest.ReplyRecipe {
		return r, nil // the recipe's step checks the reply and asks again itself
	}
	if schema == nil {
		return r, fmt.Errorf("local model: %s has no reply schema", tag)
	}
	check, err := schema.Resolve(nil)
	if err != nil {
		return r, fmt.Errorf("local model: the reply schema of %s: %w", tag, err)
	}
	r.check = check
	return r, nil
}

// The causes of a bad reply. They leave the reply out: it may quote raw text.
var (
	errNotJSON   = errors.New("the reply is not JSON")
	errOffSchema = errors.New("the reply does not fit its schema")
)

func (r replyShape) accepts(text string) error {
	if r.check == nil {
		return nil
	}
	var v any
	if json.Unmarshal([]byte(text), &v) != nil {
		return errNotJSON
	}
	if r.check.Validate(v) != nil {
		return errOffSchema
	}
	return nil
}

// localCall is one call on its way to the local model.
type localCall struct {
	guard
	run          context.Context // ends when the caller cancels, not at its deadline
	ai           config.AIConfig // the server and the model are named here
	gen          digest.Generator
	reply        replyShape
	system, user string
	session      string // for the cloud only
	loadErr      error  // of the last load
	promptLimit  int64  // the tokens a prompt may have, set by load
	loaded       bool   // the model was there and loaded, once in this call
	sent         bool   // the model was given the prompt
	waited       bool   // the lock was not free: others had a part of the caller's time
}

// load checks that the server and the model are on this Mac, loads the model
// and sets the room its context has for the prompt. For a call planned for the
// cloud it only looks: with the model there, the call waits for a new plan.
func (c *localCall) load(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, loadLimit)
	defer cancel()
	planned := digest.CloudPlanned(c.run)
	check := c.d.CheckLocal
	if planned {
		check = c.d.CheckOnThisMac
	}
	st, err := check(ctx, localserver.Registered().ServerAddress(c.ai), c.ai.LocalOnly.Model)
	// The server said so, or had the model and did not finish in loadLimit.
	if err != nil && st.OnThisMac && (st.Reachable || ctx.Err() != nil) && c.run.Err() == nil {
		return c.waiting(c.run, ModelNotLoaded, err)
	}
	if err := c.ready(st, err); err != nil {
		return err
	}
	if planned {
		return c.waiting(c.run, ModelBack, nil)
	}
	c.loaded = true
	if err := c.roomy(st); err != nil {
		return err
	}
	c.promptLimit = int64(st.ContextTokens - replyTokens)
	return nil
}

// roomy is a Waiting when the model runs with too small a context.
func (c *localCall) roomy(st localserver.State) error {
	if st.ContextTokens < minContextTokens {
		return c.waiting(c.run, ContextTooSmall, fmt.Errorf("the server reports %d tokens", st.ContextTokens))
	}
	return nil
}

// ready is nil only when a check confirmed that the model runs on this Mac.
func (c *localCall) ready(st localserver.State, err error) error {
	if c.run.Err() != nil {
		return c.run.Err()
	}
	answer := localserver.AnswerFrom(st, err)
	if answer == localserver.AnswerReady {
		return nil
	}
	wait := c.waiting(c.run, ReasonOf(answer), err)
	// A model this call loaded ended the outage, also one still on record. A
	// prompt is only given to a loaded model, so none was sent either.
	wait.Missing = !c.loaded && (answer == localserver.AnswerRefused || answer == localserver.AnswerNoModel)
	return wait
}

// generate asks the loaded model, a second time at once after a bad reply. The
// caller holds the lock, and ctx ends callLimit after it was taken. The usage
// covers both tries.
func (c *localCall) generate(ctx context.Context) (string, *digest.Usage, error) {
	if c.loadErr != nil {
		return "", nil, c.loadErr
	}
	if promptTokens(c.system, c.user) > c.promptLimit {
		return "", nil, &ItemError{Kind: TooLong, Limit: c.promptLimit}
	}
	text, usage, err := c.try(ctx)
	var item *ItemError
	if errors.As(err, &item) && item.Kind == BadReply {
		// The first try can have taken minutes, and the Mac be unplugged since.
		if err = c.available(c.run, c.ai.LocalOnly); err == nil {
			var second *digest.Usage
			text, second, err = c.try(ctx)
			usage = sum(usage, second)
		}
	}
	if c.sent {
		markSent(err)
		if !c.waited && errors.Is(err, context.Canceled) && errors.Is(context.Cause(c.run), context.DeadlineExceeded) {
			err = cutOff{}
		}
	}
	return text, usage, err
}

// try sends the prompt once. A cloud model can appear under the same name at
// any time, so where the model runs is checked right before.
func (c *localCall) try(ctx context.Context) (string, *digest.Usage, error) {
	st, err := c.d.CheckOnThisMac(ctx, localserver.Registered().ServerAddress(c.ai), c.ai.LocalOnly.Model)
	if ctx.Err() != nil && c.run.Err() == nil {
		// The first try and the check after it used up the time. The server
		// answered that check, so it is not to blame.
		return "", nil, &ItemError{Kind: TimedOut, Cause: ctx.Err()}
	}
	if err := c.ready(st, err); err != nil {
		return "", nil, err
	}
	if err := digest.CheckSend(ctx); err != nil {
		return "", nil, err
	}
	// The options, even empty, also keep the request on this Mac: no proxy, no
	// redirect, only a loopback peer; and they report a cut reply.
	c.sent = true
	text, usage, _, err := c.gen.Generate(localserver.WithCallOptions(ctx, c.reply.options), c.system, c.user, "")
	if err == nil || badReply(err) {
		answeredAt.Store(time.Now().UnixNano())
	}
	if usage != nil && usage.AllInput() >= c.promptLimit && (err == nil || badReply(err)) {
		// The estimate was too low. A server cuts such a prompt without a
		// word, so the reply may be about a part of it.
		return "", usage, &ItemError{Kind: TooLong, Cause: err}
	}
	if err != nil {
		return "", usage, c.explain(ctx, err)
	}
	if err := c.reply.accepts(text); err != nil {
		return "", usage, &ItemError{Kind: BadReply, Cause: err}
	}
	return text, usage, nil
}

// explain tells trouble with the server, which makes everything wait, from
// trouble with this one item, which must not hold up the others.
func (c *localCall) explain(ctx context.Context, err error) error {
	category := providers.Unknown
	var failure *providers.Failure
	if errors.As(err, &failure) {
		category = failure.Category
	}
	switch {
	case c.run.Err() != nil:
		return c.run.Err()
	case ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded):
		return c.itemUnlessDown(TimedOut, err)
	case badReply(err):
		return &ItemError{Kind: BadReply, Cause: err}
	case category == providers.ContextLimit:
		return &ItemError{Kind: TooLong, Cause: err}
	case category == providers.Model || category == providers.Overload ||
		category == providers.RateLimit || category == providers.Auth:
		return c.failed(localserver.AnswerOf(err), category, err)
	}
	// A dropped connection is the server going away, for example a restart: by
	// the time it is asked again it may be back, and the item is not to blame.
	if digest.NetworkFailure(err) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return c.failed(localserver.AnswerOf(err), category, err)
	}
	return c.itemUnlessDown(BadReply, err)
}

func badReply(err error) bool {
	var failure *providers.Failure
	return errors.Is(err, localserver.ErrCutReply) ||
		(errors.As(err, &failure) && failure.Category == providers.InvalidOutput)
}

// itemUnlessDown blames the item when the server still answers a one-word
// call, which holds no raw text.
func (c *localCall) itemUnlessDown(kind ItemKind, cause error) error {
	ctx, cancel := context.WithTimeout(digest.WithSource(c.run, "probe"), answerLimit)
	defer cancel()
	_, _, _, err := c.gen.Generate(localserver.WithCallOptions(ctx, localserver.CallOptions{Reasoning: "none"}), "", probePrompt, "")
	switch {
	case c.run.Err() != nil:
		return c.run.Err()
	case err != nil && !badReply(err):
		return c.failed(localserver.AnswerOf(err), providers.Unknown, cause)
	}
	return &ItemError{Kind: kind, Cause: cause}
}

// failed is a Waiting after a model call. Only the category is logged: a
// server's own message may quote the prompt.
func (c *localCall) failed(a localserver.Answer, category providers.ErrorCategory, cause error) error {
	r := ReasonOf(a)
	c.logWaiting(c.run, r, string(category))
	return &Waiting{Reason: r, Cause: cause}
}

// waiting is a Waiting found before anything raw was sent, so its cause holds
// no raw text and is logged.
func (g guard) waiting(ctx context.Context, r Reason, cause error) *Waiting {
	detail := ""
	if cause != nil {
		detail = cause.Error()
	}
	g.logWaiting(ctx, r, detail)
	return &Waiting{Reason: r, Cause: cause}
}

func (g guard) logWaiting(ctx context.Context, r Reason, detail string) {
	tag, _ := digest.SourceFromContext(ctx)
	if tag == "" {
		tag = "an untagged call"
	}
	if detail != "" {
		detail = " (" + detail + ")"
	}
	g.d.Logf("local model: %s waits: %s%s", tag, r.Text(), detail)
}

func sum(a, b *digest.Usage) *digest.Usage {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	total := *a
	total.Add(b.Tokens)
	return &total
}

type stopKey struct{}

// WithStop makes the end of ctx itself stop every local call made under it. A
// call made with a shorter deadline needs it: once that deadline has passed,
// its own context no longer shows a later cancel (a shutdown, Ctrl-C).
func WithStop(ctx context.Context) context.Context {
	return context.WithValue(ctx, stopKey{}, ctx)
}

// untilCancelled is ctx without its deadline: it ends when the caller cancels.
func untilCancelled(ctx context.Context) (context.Context, context.CancelFunc) {
	run, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	unwatch := onCancel(ctx, cancel)
	unwatchStop := func() bool { return true }
	if stop, ok := ctx.Value(stopKey{}).(context.Context); ok {
		unwatchStop = onCancel(stop, cancel)
	}
	return run, func() {
		unwatch()
		unwatchStop()
		cancel(nil)
	}
}

func onCancel(ctx context.Context, cancel context.CancelCauseFunc) (unwatch func() bool) {
	return context.AfterFunc(ctx, func() {
		if errors.Is(ctx.Err(), context.Canceled) {
			cancel(context.Cause(ctx))
		}
	})
}

// cutOff is the cancel of a call whose caller ran out of its own time while the
// model had the prompt. To everyone it is context.Canceled; only a caller that
// asks (CutAsTimeout) takes it for more.
type cutOff struct{}

func (cutOff) Error() string { return context.Canceled.Error() }

// Unwrap implements errors.Unwrap.
func (cutOff) Unwrap() error { return context.Canceled }

// CutAsTimeout is err, or, when the caller's own time ran out while the local
// model worked at the prompt, the TimedOut failure of that item. It is for a
// caller whose time is shorter than a local call may take and holds one item
// only: without it such an item would be tried again for ever. The caller says
// that its time ran out by the cause context.DeadlineExceeded of its cancel. A
// stop, and a call that had to wait for the lock first, stay as they are.
func CutAsTimeout(err error) error {
	var cut cutOff
	if !errors.As(err, &cut) {
		return err
	}
	return &ItemError{Kind: TimedOut, Cause: err, Sent: true}
}
