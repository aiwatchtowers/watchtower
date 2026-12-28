package ideas

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/prompts"
)

// streamCandidate is one mined idea or decision candidate, in the JSON shape
// both the ideas.digest_email and ideas.digest_jira prompts emit (see
// internal/prompts/defaults.go's defaultIdeasDigestEmail/Jira) — shared by
// both this file and jira_digest.go.
type streamCandidate struct {
	Text   string `json:"text"`
	Author string `json:"author"`
	Ref    string `json:"ref"`
}

// streamTopic groups mined candidates under a short headline.
type streamTopic struct {
	Title     string            `json:"title"`
	Summary   string            `json:"summary"`
	Ideas     []streamCandidate `json:"ideas"`
	Decisions []streamCandidate `json:"decisions"`
}

// streamTopics is the top-level JSON shape both stage-1 prompts return, and
// what stream_digests.topics_json holds (the array of streamTopic). Topics is
// a POINTER for the same reason consolidateResult.Ops is: a reply that omits
// the key entirely answered nothing and must be treated as a model error (no
// row, floor unchanged), not as an empty-but-valid verdict.
type streamTopics struct {
	Topics *[]streamTopic `json:"topics"`
}

// validateRefs drops every candidate whose Ref is not in validTags — the
// model is never trusted to copy a ref correctly (the model only proposes,
// Go disposes). A topic left with no surviving candidates is dropped too.
// Always returns a non-nil slice (possibly empty) so its json.Marshal is a
// well-formed "[]", never "null" — stream_digests.topics_json must stay a
// valid array for the stage-2 consolidator.
func validateRefs(topics []streamTopic, validTags map[string]bool) []streamTopic {
	out := []streamTopic{}
	for _, t := range topics {
		t.Ideas = filterCandidates(t.Ideas, validTags)
		t.Decisions = filterCandidates(t.Decisions, validTags)
		if len(t.Ideas) == 0 && len(t.Decisions) == 0 {
			continue
		}
		out = append(out, t)
	}
	return out
}

func filterCandidates(cands []streamCandidate, validTags map[string]bool) []streamCandidate {
	out := []streamCandidate{}
	for _, c := range cands {
		if validTags[c.Ref] {
			out = append(out, c)
		}
	}
	return out
}

// maxMessagesPerThread caps a poison thread at its OLDEST N messages so a
// single oversized thread cannot blow the prompt budget (the
// internal/memory/gmail_extract.go groupGmailThreads precedent, which keeps
// the newest because it mines for recency).
//
// Oldest, not newest, because this pass owns a floor: whatever the cap leaves
// out must stay ABOVE the floor to be mined next run (IDEA-01), and only the
// tail can. Keeping the newest would either bury the excluded older messages
// or pin the floor below them forever, re-loading the same thread every cycle.
const maxMessagesPerThread = 50

// maxTieDrainUnits bounds how large a boundary group the prompt-budget cut
// will drain past its cap (the db.BoundarySecondRowLimit precedent). Because a
// tie group all shares one timestamp and both reloads are strictly
// greater-than, such a group is all-or-nothing: whatever is not drained goes
// under the floor unmined. The ceiling is therefore sized so that ordinary
// bulk activity never reaches it, not so that it trims a typical load —
// exceeding it is a fault, and the pass logs it as one.
//
// 1000 for three reasons specific to these two sources:
//   - Jira: Atlassian's own bulk-change operation caps at 1000 issues, so no
//     single bulk edit can stamp more than that; and updated_at carries
//     milliseconds, so even a maximal one spreads across many timestamps.
//   - Gmail: internal_date is the receipt second, and 1000 messages landing in
//     one mailbox within the same second is an import or migration artifact,
//     not mail.
//   - Reaching it at all requires the loaders' own unbounded boundary drains:
//     one pass loads at most 500 Gmail messages or 300 Jira issues, so a group
//     this large can only have arrived through the LIMIT -1 re-read those
//     drains use, which is already the pathological branch.
const maxTieDrainUnits = 1000

// tieDrainBudgetFactor bounds the boundary drain in the OTHER dimension —
// bytes — because a ceiling that is out of reach in units gives no protection
// in the dimension that actually fails. maxTieDrainUnits counts units; a
// thousand fat ones (a Jira issue renders up to ~10.5 KB) build a prompt no
// model will accept, and an over-context call is the worst outcome available
// here: mineStreamTopics errors, the floor correctly does NOT advance, and the
// next cycle rebuilds the same oversized drain — losing the tie group AND
// everything above it, permanently, while paying for the failing call every
// cycle. Stopping short and advancing loses only the undrained tie-mates, and
// says so.
//
// The byte ceiling therefore inherits the unit ceiling's disposition exactly:
// stop, advance the floor anyway, and report a counted fault. It never
// retreats — a drain that stops without advancing is the stall two rounds of
// this wave were spent removing.
//
// Ten times the DEFAULT prompt budget: five times a 200-issue bulk edit's
// ~120 KB, so ordinary bulk activity cannot reach it, while 600 KB stays inside
// a ~200k-token light-tier context with margin (~150k tokens at ~4 chars/token),
// which is the thing being protected.
const tieDrainBudgetFactor = 10

// tieDrainCharCeiling is the largest block the boundary drain may build. It is
// pinned to the DEFAULT prompt budget rather than the configured one, in BOTH
// directions, which is why it is a constant and not a function of
// ideas.max_prompt_chars:
//   - A LOWERED budget must not shrink it. The drain already bypasses
//     ideas.max_prompt_chars by design, and the model's context does not shrink
//     because the owner turned down a cost knob; a budget-relative ceiling would
//     start discarding tie-mates far below any real context limit.
//   - A RAISED budget must not grow it. That is the dangerous direction: at
//     120 000 (the value catchup.max_prompt_chars already uses) a relative
//     ceiling would reach 1.2 MB ≈ 300k tokens, past a 200k context — raising
//     the protection out from under itself and restoring the very over-context
//     stall the bound exists to prevent.
const tieDrainCharCeiling = config.DefaultIdeasMaxPromptChars * tieDrainBudgetFactor

// drainCeilings renders both bounds plus what the drain actually built, so a
// fault line says which ceiling stopped it without the renderer having to
// report that separately: a block at the char ceiling was stopped by bytes, a
// small block by units.
func drainCeilings(blockChars int) string {
	return fmt.Sprintf("its ceilings (%d units / %d chars, block %d chars)",
		maxTieDrainUnits, tieDrainCharCeiling, blockChars)
}

// emailThread is one email thread grouped for the ideas email pre-digest (an
// IMAP message is a thread of its own, IMAP stores no thread id) — a
// local, deliberately independent copy of the shape
// internal/memory/gmail_extract.go's groupGmailThreads builds: the ideas
// registry mines topics, memory mines episodes, and the two packages must
// not import each other.
type emailThread struct {
	threadID     string
	subject      string
	participants []string
	messages     []db.GmailExtractMessage
}

// groupThreads groups accountID's ts-ordered gmail messages into per-thread
// units keyed by thread_id: the first non-empty subject wins, participants
// are distinct "name <email>" senders in first-seen order, and a thread is
// capped at its OLDEST maxMessagesPerThread messages — oldest because the cap
// must leave its remainder ABOVE this pass's floor to be mined next run, and
// only a thread's tail can be (see maxMessagesPerThread). Capping the other
// way round leaves a floor that cannot advance at all.
func groupThreads(msgs []db.GmailExtractMessage) []emailThread {
	index := make(map[string]int)
	var threads []emailThread
	for _, m := range msgs {
		i, ok := index[m.ThreadID]
		if !ok {
			i = len(threads)
			index[m.ThreadID] = i
			threads = append(threads, emailThread{threadID: m.ThreadID})
		}
		th := &threads[i]
		if th.subject == "" && m.Subject != "" {
			th.subject = m.Subject
		}
		th.messages = append(th.messages, m)
	}
	for i := range threads {
		if len(threads[i].messages) > maxMessagesPerThread {
			threads[i].messages = threads[i].messages[:maxMessagesPerThread]
		}
		threads[i].participants = distinctSenders(threads[i].messages)
	}
	return threads
}

// distinctSenders returns a thread's distinct "name <email>" sender labels in
// first-seen order.
func distinctSenders(msgs []db.GmailExtractMessage) []string {
	seen := make(map[string]bool)
	var out []string
	for _, m := range msgs {
		label := senderLabel(m.FromName, m.FromEmail)
		if label == "" || seen[label] {
			continue
		}
		seen[label] = true
		out = append(out, label)
	}
	return out
}

func senderLabel(name, email string) string {
	name = strings.TrimSpace(name)
	email = strings.TrimSpace(email)
	switch {
	case name != "" && email != "":
		return name + " <" + email + ">"
	case email != "":
		return email
	default:
		return name
	}
}

// emailExcerptBytes caps each message's rendered excerpt.
const emailExcerptBytes = 240

// mailbox is one source the email pre-digest mines: a Gmail-enabled Google
// account (source "gmail", a google_accounts row) or a connected IMAP/Outlook
// mailbox (source "imap", an email_accounts row). source is both the
// stream_digests.source value and the ref-tag prefix. Both kinds run the same
// pass — same rendering, floor rules and backfill — and differ only in where
// their messages and floor live (the Pipeline mail* methods below).
type mailbox struct {
	source string
	id     int64
}

func gmailBox(id int64) mailbox { return mailbox{source: "gmail", id: id} }
func imapBox(id int64) mailbox  { return mailbox{source: "imap", id: id} }

// mailScope is the stream_digests.scope a mailbox's row carries: "" for Gmail
// (as before), the mailbox's address — or its label when the login is not an
// address — for IMAP/Outlook, so two mailboxes' "Email" digests read apart.
func (p *Pipeline) mailScope(mb mailbox) (string, error) {
	if mb.source != "imap" {
		return "", nil
	}
	a, err := p.db.GetEmailAccount(mb.id)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", mb.what(), err)
	}
	if strings.Contains(a.EmailAddress, "@") {
		return a.EmailAddress, nil
	}
	return a.Label, nil
}

// refPrefix is the start of every ref tag this mailbox's lines carry.
func (mb mailbox) refPrefix() string { return mb.source + ":" }

// what labels the mailbox in log lines and errors.
func (mb mailbox) what() string {
	if mb.source == "imap" {
		return fmt.Sprintf("imap mailbox %d", mb.id)
	}
	return fmt.Sprintf("email account %d", mb.id)
}

// mailboxes lists every mailbox the email pre-digest mines: each Gmail-enabled
// Google account, then each connected IMAP/Outlook mailbox, oldest first. An
// IMAP/Outlook mailbox whose address is already mined — as a Gmail account or
// an earlier mailbox (the same Gmail inbox connected over IMAP too) — is
// skipped and logged, so the same mail is never paid for twice.
func (p *Pipeline) mailboxes() ([]mailbox, error) {
	google, err := p.db.ListGoogleAccounts()
	if err != nil {
		return nil, fmt.Errorf("listing google accounts: %w", err)
	}
	imap, err := p.db.ListEmailAccounts()
	if err != nil {
		return nil, fmt.Errorf("listing email accounts: %w", err)
	}
	var out []mailbox
	seen := map[string]bool{}
	for _, a := range google {
		if a.GmailEnabled {
			out = append(out, gmailBox(a.ID))
			seen[mailAddress(a.Email)] = true
		}
	}
	for _, a := range imap {
		addr := mailAddress(a.EmailAddress)
		if addr != "" && seen[addr] {
			p.logf("ideas: imap mailbox %d skipped: its address is already mined as another mailbox", a.ID)
			continue
		}
		seen[addr] = addr != ""
		out = append(out, imapBox(a.ID))
	}
	return out, nil
}

// mailAddress normalises a mailbox address for the duplicate check.
func mailAddress(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// mines reports whether mb is one of the mailboxes the email pre-digest mines
// (see mailboxes): a duplicate-address mailbox is not.
func (p *Pipeline) mines(mb mailbox) (bool, error) {
	boxes, err := p.mailboxes()
	if err != nil {
		return false, err
	}
	for _, b := range boxes {
		if b == mb {
			return true, nil
		}
	}
	return false, nil
}

// mailFloor reads the mailbox's stored ideas floor.
func (p *Pipeline) mailFloor(mb mailbox) (float64, error) {
	if mb.source == "imap" {
		return p.db.IdeasImapFloor(mb.id)
	}
	return p.db.IdeasEmailFloor(mb.id)
}

// setMailFloor writes the mailbox's stored ideas floor.
func (p *Pipeline) setMailFloor(mb mailbox, ts float64) error {
	if mb.source == "imap" {
		return p.db.SetIdeasImapFloor(mb.id, ts)
	}
	return p.db.SetIdeasEmailFloor(mb.id, ts)
}

// mailNewestTS returns the time of the mailbox's newest synced message (unix
// seconds, 0 = none yet): Gmail's sync watermark, or the newest stored IMAP
// message's date (the IMAP sync watermark is a UID, not a time).
func (p *Pipeline) mailNewestTS(mb mailbox) (float64, error) {
	if mb.source == "imap" {
		return p.db.ImapNewestMessageTS(mb.id)
	}
	return p.db.GetGmailAccountWatermark(mb.id)
}

// listMail loads the mailbox's messages above floor (bounded by beforeTS when
// non-zero), oldest first. An IMAP message is its own thread (IMAP stores no
// thread id).
func (p *Pipeline) listMail(mb mailbox, floor, beforeTS float64, limit int) ([]db.GmailExtractMessage, error) {
	if mb.source == "imap" {
		return p.db.ListImapMessagesForExtract(mb.id, floor, beforeTS, limit)
	}
	return p.db.ListGmailThreadsForExtract(mb.id, floor, beforeTS, limit)
}

// emailThreadTag is the one place the email stage-1 ref format is spelled
// out — "gmail:<accountID>:<threadID>", or "imap:<accountID>:<uidvalidity>-<uid>"
// for an IMAP message: renderEmailBlock stamps it into the block and the tag
// set, and renderedEmailWindow reads it back to decide which messages this run
// may claim. Both must agree, or the floor would advance over material the
// model was never shown.
func emailThreadTag(mb mailbox, threadID string) string {
	return fmt.Sprintf("%s:%d:%s", mb.source, mb.id, threadID)
}

// renderEmailBlock renders one numbered line per thread — "[n] <subject>
// (<tag>): <participants> — <excerpts>" — and returns the set of
// emailThreadTag tags a candidate's ref must copy
// exactly to survive validateRefs. Threads are appended whole until maxChars
// is spent; a thread that doesn't fit is left out of BOTH the block and the
// tag set, so a candidate can never validate against material the model was
// never shown.
//
// The OLDEST thread is always rendered, even when it alone exceeds maxChars.
// A pass that rendered nothing could advance no floor (IDEA-01) and would
// therefore re-read the same un-renderable thread forever, mining nothing: a
// stall loses the window as surely as a dishonest floor would. A bounded
// single-thread overshoot is the lesser evil, and the caller logs it — a
// returned block longer than maxChars is exactly that signal.
//
// drainThrough (0 = off) is the second escape, used only on a re-render: every
// thread whose OLDEST message carries that timestamp is rendered regardless of
// the budget, up to maxTieDrainUnits of them, so the floor can pass that whole
// timestamp. See renderEmailWindow.
func renderEmailBlock(mb mailbox, threads []emailThread, maxChars int, drainThrough float64) (string, map[string]bool) {
	var b strings.Builder
	tags := make(map[string]bool, len(threads))
	budget := maxChars
	drained := 0
	n := 0
	for _, th := range threads {
		tag := emailThreadTag(mb, th.threadID)
		n++
		line := renderEmailThread(n, tag, th)
		tie := drainThrough != 0 && th.messages[0].TSUnix == drainThrough &&
			drained < maxTieDrainUnits && b.Len()+len(line) <= tieDrainCharCeiling
		if len(line) > budget && len(tags) > 0 && !tie {
			n-- // keep the numbering contiguous, like renderProject's twin
			if drainThrough == 0 {
				break // the oldest thread renders regardless; see the doc comment
			}
			continue // a later thread may still belong to the drained group
		}
		if len(line) > budget {
			drained++
		}
		budget -= len(line)
		tags[tag] = true
		b.WriteString(line)
	}
	return b.String(), tags
}

// renderEmailThread renders one thread's numbered line — renderEmailBlock's
// indivisible unit.
func renderEmailThread(n int, tag string, th emailThread) string {
	subject := th.subject
	if subject == "" {
		subject = "(no subject)"
	}
	var excerpts []string
	for _, m := range th.messages {
		if ex := capBytes(oneLine(m.BodyText), emailExcerptBytes); ex != "" {
			excerpts = append(excerpts, ex)
		}
	}
	return fmt.Sprintf("[%d] %s (%s): %s — %s\n", n, subject, tag,
		strings.Join(th.participants, ", "), strings.Join(excerpts, " / "))
}

// renderedEmailMessages returns the ids of the messages actually rendered into
// the block: those belonging to a thread in renderedTags, and within it only
// the ones that survived the maxMessagesPerThread cap (groupThreads has
// already trimmed each thread's slice). Message-level, not thread-level: a
// capped thread's tail was never shown, so the floor may not pass it either.
func renderedEmailMessages(mb mailbox, threads []emailThread, renderedTags map[string]bool) map[string]bool {
	ids := make(map[string]bool, len(threads))
	for _, th := range threads {
		if !renderedTags[emailThreadTag(mb, th.threadID)] {
			continue
		}
		for _, m := range th.messages {
			ids[m.MessageID] = true
		}
	}
	return ids
}

// countUnrenderedEmailTies counts the threads at boundaryTS that the drain
// ceiling left out — the material the floor is about to pass over, reported in
// the fault log so the loss is a number the owner can see rather than an
// inference.
func countUnrenderedEmailTies(mb mailbox, threads []emailThread, renderedTags map[string]bool, boundaryTS float64) int {
	n := 0
	for _, th := range threads {
		if th.messages[0].TSUnix == boundaryTS && !renderedTags[emailThreadTag(mb, th.threadID)] {
			n++
		}
	}
	return n
}

// emailWindow is what one email pass may claim: the period its stream_digests
// row covers and the furthest its floor may advance.
type emailWindow struct {
	minTS, maxTS float64
	// boundaryTS is the timestamp the prompt budget cut inside — set only when
	// ok is false, and the group the caller must drain before the floor can
	// pass it.
	boundaryTS float64
	ok         bool
}

// renderedEmailWindow decides that window from the messages actually rendered
// (renderedEmailMessages).
//
// msgs arrives ordered by timestamp ascending, so the scan stops at the first
// message the prompt budget left out: everything below that point was
// rendered, everything from it on must stay unclaimed. A plain max over
// rendered threads would not do — thread render order follows each thread's
// FIRST message, so a dropped thread can hold messages older than a rendered
// one's, and the floor would bury them (IDEA-01).
//
// Stopping there is not enough either, because the reload is strictly
// greater-than over a second-granular internal_date: a rendered message TYING
// with the first dropped one would put the floor exactly on a timestamp that
// still holds unmined material. The trailing tie is therefore trimmed off the
// claim — the trimPartialBoundarySecond rule, at the prompt-budget cut this
// time rather than the loader's LIMIT cut.
//
// ok is false when trimming leaves nothing: the cut landed entirely inside one
// timestamp, so no honest floor exists below it and the caller must drain that
// whole group instead (boundaryTS).
func renderedEmailWindow(msgs []db.GmailExtractMessage, renderedIDs map[string]bool) emailWindow {
	n := 0
	for _, m := range msgs {
		if !renderedIDs[m.MessageID] {
			break
		}
		n++
	}
	if n == len(msgs) {
		return emailWindow{minTS: msgs[0].TSUnix, maxTS: msgs[n-1].TSUnix, ok: true}
	}
	boundary := msgs[n].TSUnix
	for n > 0 && msgs[n-1].TSUnix == boundary {
		n--
	}
	if n == 0 {
		return emailWindow{boundaryTS: boundary}
	}
	return emailWindow{minTS: msgs[0].TSUnix, maxTS: msgs[n-1].TSUnix, ok: true}
}

// mineStreamTopics performs one stage-1 AI call over block and returns the
// topics that survived ref validation against renderedTags. promptID doubles
// as the digest source tag (the two are the same string for both stage-1
// passes). A generator, extraction, parse, or missing-"topics"-key failure
// returns an error, so the caller writes no row and leaves its floor untouched
// (IDEA-01). Shared by the Gmail and Jira passes, which differ only in their
// prompt and their tag vocabulary. what labels the account in the log.
//
// refPrefix ("" = none) is a ref-tag prefix the pass needs the model to copy.
// A stored template that never mentions it — a customized or pre-v3
// ideas.digest_email, written when only "gmail:" tags existed — gets a short
// ref instruction appended, so an IMAP mailbox's candidates are not all
// rejected for refs the template told the model to write in another shape.
func (p *Pipeline) mineStreamTopics(ctx context.Context, promptID, what, block, refPrefix string, renderedTags map[string]bool) ([]streamTopic, error) {
	tmpl := p.getPrompt(promptID, "")
	system := fmt.Sprintf(tmpl, prompts.Directive(p.language()))
	if refPrefix != "" && !strings.Contains(tmpl, refPrefix) {
		system += fmt.Sprintf("\n\nRef tags in this input start with %q: copy the tag in parentheses on the numbered line EXACTLY as the ref.", refPrefix)
	}

	ctx = digest.WithSource(ctx, promptID)
	local := p.staysLocal(ctx, promptID)
	reply, usage, _, err := p.generator.Generate(ctx, system, block, "")
	localonly.NoteCall(ctx, p.db, p.logf, promptID, err)
	p.accumulateUsage(usage)
	if err != nil {
		return nil, fmt.Errorf("generating %s: %w", promptID, err)
	}

	topics, proposed, err := p.readStreamTopics(promptID, what, reply, renderedTags)
	if err == nil && local && proposed > 0 && len(topics) == 0 {
		// Dropping them all is the end of it for a cloud reply (IDEA-02); the
		// local model gets its attempts to cite what it was shown.
		err = errNothingShownCited
	}
	if err != nil {
		return nil, p.localBadReply(ctx, promptID, local, err)
	}
	return topics, nil
}

// readStreamTopics parses a stage-1 reply: the topics that survived ref
// validation, and how many candidates the reply proposed.
func (p *Pipeline) readStreamTopics(promptID, what, reply string, renderedTags map[string]bool) (topics []streamTopic, proposed int, err error) {
	raw, err := prompts.ExtractJSONObject(reply)
	if err != nil {
		return nil, 0, fmt.Errorf("extracting %s JSON: %w", promptID, err)
	}
	var parsed streamTopics
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, 0, fmt.Errorf("parsing %s JSON: %w", promptID, err)
	}
	if parsed.Topics == nil {
		return nil, 0, fmt.Errorf("%s reply has no \"topics\" key", promptID)
	}
	topics = validateRefs(*parsed.Topics, renderedTags)
	// Log what validation threw away, so "the model found nothing" and "the
	// model found topics but every ref was rejected" read differently in the
	// log.
	proposed = countCandidates(*parsed.Topics)
	if kept := countCandidates(topics); kept < proposed {
		p.logf("ideas: %s: dropped %d of %d proposed candidates whose ref is not among the rendered tags", what, proposed-kept, proposed)
	}
	return topics, proposed, nil
}

func countCandidates(topics []streamTopic) int {
	n := 0
	for _, t := range topics {
		n += len(t.Ideas) + len(t.Decisions)
	}
	return n
}

// insertStreamTopics writes one stream_digests row carrying topics, or writes
// nothing at all when validation left nothing behind. An empty row is a digest
// with no content: it badges the Desktop Digests feed as unread for nothing,
// and it marks a window as covered on the strength of material it does not
// carry. The caller still advances its floor — the window was genuinely mined,
// it simply had nothing worth recording (IDEA-01's converse clause). what
// labels the account in the skip log.
func (p *Pipeline) insertStreamTopics(row db.StreamDigest, topics []streamTopic, what string) error {
	if len(topics) == 0 {
		p.logf("ideas: %s: no topics survived validation, no stream_digests row written", what)
		return nil
	}
	topicsJSON, err := json.Marshal(topics)
	if err != nil {
		return fmt.Errorf("marshaling stream digest topics: %w", err)
	}
	row.TopicsJSON = string(topicsJSON)
	if _, err := p.db.InsertStreamDigest(row); err != nil {
		return fmt.Errorf("inserting stream digest: %w", err)
	}
	return nil
}

// runEmailDigests is the ideas registry's email pre-digest pass: one Generate
// call per mailbox (each Gmail-enabled Google account and each connected
// IMAP/Outlook mailbox), over the thread window newer than that mailbox's
// ideas floor (google_accounts / email_accounts .ideas_email_floor). A nil
// generator is a clean no-op (the inbox pipeline.go:253 pattern). Per-account
// errors are logged and the loop continues to the next account; all errors are joined once every account has had a turn. The
// thread window is unbounded above (Run's ordinary daemon/incremental path);
// a backfill run bounds runEmailDigestAccount itself to scope one pass to a
// slice of history.
func (p *Pipeline) runEmailDigests(ctx context.Context) error {
	if p.generator == nil {
		return nil
	}
	boxes, err := p.mailboxes()
	if err != nil {
		return fmt.Errorf("ideas: %w", err)
	}
	var firstErr error
	for _, mb := range boxes {
		if err := p.runEmailDigestAccount(ctx, mb, time.Time{}); err != nil {
			p.logf("ideas: email digest %s: %v", mb.what(), err)
			firstErr = errors.Join(firstErr, err)
		}
	}
	return firstErr
}

// renderEmailWindow renders one pass's block and decides the window it may
// claim, draining the boundary group when the prompt budget cut inside a
// single timestamp. Both escapes are logged: they are the only two ways a
// stage-1 prompt exceeds ideas.max_prompt_chars, and an operator who set the
// cap too low should be able to see why.
//
// It returns the threads the block holds. threads are all threads of msgs; those
// with a tag in passed (passedMail) stay out of the block, and the window claims
// them as if they were in it.
func (p *Pipeline) renderEmailWindow(mb mailbox, msgs []db.GmailExtractMessage, threads []emailThread, passed map[string]bool, budget int) ([]emailThread, emailWindow) {
	var live []emailThread
	for _, th := range threads {
		if !passed[emailThreadTag(mb, th.threadID)] {
			live = append(live, th)
		}
	}
	render := func(drainThrough float64) (blockLen int, shown []emailThread, claimed map[string]bool) {
		block, tags := renderEmailBlock(mb, live, budget, drainThrough)
		for _, th := range live {
			if tags[emailThreadTag(mb, th.threadID)] {
				shown = append(shown, th)
			}
		}
		maps.Copy(tags, passed)
		return len(block), shown, tags
	}

	blockLen, shown, claimed := render(0)
	if blockLen > budget {
		p.logf("ideas: %s: thread %s alone renders %d chars, over the %d-char ideas.max_prompt_chars cap — rendered anyway so this window is mined instead of stalling",
			mb.what(), emailThreadTag(mb, live[0].threadID), blockLen, budget)
	}
	win := renderedEmailWindow(msgs, renderedEmailMessages(mb, threads, claimed))
	if win.ok {
		return shown, win
	}

	// The cut landed inside one timestamp, and internal_date is
	// second-granular, so several threads sharing a second is ordinary. No
	// floor below that second is claimable, so render the whole group rather
	// than stall — the loader already drains its own LIMIT cut this way.
	blockLen, shown, claimed = render(win.boundaryTS)
	p.logf("ideas: %s: the %d-char ideas.max_prompt_chars cap cut inside second %.0f — rendered that whole group (%d chars) so the floor can pass it",
		mb.what(), budget, win.boundaryTS, blockLen)

	drained := renderedEmailWindow(msgs, renderedEmailMessages(mb, threads, claimed))
	if drained.ok {
		return shown, drained
	}
	// More than maxTieDrainUnits threads share that second. The floor passes it
	// anyway — the alternative is a pass that can never move — so this is the
	// one branch where material is genuinely lost, and it is a fault, not a
	// statistic: the ceiling is sized so ordinary traffic cannot reach it.
	p.logf("ideas: ERROR: %s account %d: %d thread(s) sharing second %.0f were NOT rendered — the boundary drain stopped at %s; the floor passes that second, so they will not be mined",
		mb.source, mb.id, countUnrenderedEmailTies(mb, threads, claimed, win.boundaryTS), win.boundaryTS,
		drainCeilings(blockLen))
	return shown, emailWindow{minTS: msgs[0].TSUnix, maxTS: win.boundaryTS, ok: true}
}

// initEmailFloor stamps a never-initialized mailbox's ideas floor at its
// newest synced message's time and mines nothing — no backfill, the memory
// jira_ingest.go:80 precedent. For Gmail that is gmail_last_internal_date (the
// newest synced message's internal_date), for IMAP the newest stored
// message's date. No synced mail yet leaves the floor at 0 for the next run
// to initialize.
func (p *Pipeline) initEmailFloor(mb mailbox) error {
	maxTS, err := p.mailNewestTS(mb)
	if err != nil {
		return fmt.Errorf("getting newest synced mail time: %w", err)
	}
	if maxTS == 0 {
		return nil
	}
	if err := p.setMailFloor(mb, maxTS); err != nil {
		return fmt.Errorf("initializing ideas email floor: %w", err)
	}
	p.logf("ideas: %s floor initialized at %v, no backfill", mb.what(), maxTS)
	return nil
}

// runEmailDigestAccount runs the email pre-digest pass for one account. A
// floor of 0 (never initialized) initializes and skips extraction. Zero new
// messages is a clean no-op: no AI call, no row, floor untouched. A floor may
// only advance over threads the model actually saw (IDEA-01), which is why a
// thread too big for the whole prompt budget is rendered anyway rather than
// leaving the pass with nothing to claim and no way forward.
func (p *Pipeline) runEmailDigestAccount(ctx context.Context, mb mailbox, bound time.Time) error {
	floor, err := p.mailFloor(mb)
	if err != nil {
		return fmt.Errorf("getting ideas email floor: %w", err)
	}
	if floor == 0 {
		return p.initEmailFloor(mb)
	}
	reached, passErr := p.emailDigestPass(ctx, mb, floor, bound, true)
	if reached == floor || digest.RoutingEnabled(p.generator, ctx) {
		return passErr
	}
	if err := p.setMailFloor(mb, reached); err != nil {
		return errors.Join(passErr, fmt.Errorf("advancing ideas email floor: %w", err))
	}
	return passErr
}

// emailDigestPass mines one window of the account's mail above floor
// (bounded by bound when non-zero) and returns the floor the pass reached —
// floor itself when there was nothing to mine. Routed passes atomically commit
// output, completion and a monotonic live floor. Legacy passes leave persistence
// to the caller. Historical drains never lower the live floor.
//
// A cloud pass is all or nothing. When the local model fails at a thread, or
// goes away between two calls, a pass with keepPart commits what was mined
// before that point and returns the floor reached together with the error
// (minedPrefix). keepPart is for a caller whose next run goes on from that
// floor; one that starts over would store the same part again.
func (p *Pipeline) emailDigestPass(ctx context.Context, mb mailbox, floor float64, bound time.Time, keepPart bool) (float64, error) {
	ctx, bound, window, err := p.prepareExtraction(ctx, mb.source, mb.id, fmt.Sprint(floor), bound)
	if err != nil {
		return floor, err
	}
	floor, err = emailExtractionFloor(window, floor)
	if err != nil {
		return floor, err
	}
	if window != nil && window.Complete {
		return floor, nil
	}

	var beforeTS float64
	if !bound.IsZero() {
		beforeTS = float64(bound.Unix())
	}
	msgs, err := p.listMail(mb, floor, beforeTS, 500)
	if err != nil {
		return floor, fmt.Errorf("listing %s threads: %w", mb.source, err)
	}
	if len(msgs) == 0 {
		return floor, p.completeEmptyExtraction(ctx, fmt.Sprint(floor))
	}

	threads := groupThreads(msgs)
	ctx, local := p.planFor(ctx, prompts.IdeasDigestEmail)
	passed := p.passedMail(local, mb, threads)
	shown, win := p.renderEmailWindow(mb, msgs, threads, passed, p.maxPromptChars())
	if !win.ok {
		// Unreachable: the drain leaves every message at the boundary
		// timestamp rendered, so a non-empty msgs always yields a window. Fail
		// loudly rather than claim a floor from a zero value if that contract
		// is ever broken.
		return floor, fmt.Errorf("no thread rendered from %d %s messages", len(msgs), mb.source)
	}

	if err := digest.Preflight(digest.WithSource(ctx, prompts.IdeasDigestEmail), p.generator); err != nil {
		return floor, err
	}
	topics, done, mineErr := p.mineMail(ctx, local, mb, shown, passed)
	if mineErr != nil {
		if !keepPart {
			return floor, mineErr
		}
		if topics, win = minedPrefix(mb, msgs, threads, done, topics); !win.ok {
			return floor, mineErr
		}
	}
	minTS, maxTS := win.minTS, win.maxTS

	scope, err := p.mailScope(mb)
	if err != nil {
		return floor, errors.Join(mineErr, err)
	}
	if err := p.commitExtraction(ctx, db.StreamDigest{
		Source:     mb.source,
		AccountID:  mb.id,
		Scope:      scope,
		PeriodFrom: time.Unix(int64(minTS), 0).UTC().Format(time.RFC3339),
		PeriodTo:   time.Unix(int64(maxTS), 0).UTC().Format(time.RFC3339),
	}, topics, mb.what(), fmt.Sprint(maxTS)); err != nil {
		return floor, errors.Join(mineErr, err)
	}

	// maxTS is the newest RENDERED message, never the newest loaded one: a
	// thread the budget dropped stays above the floor and is mined next run.
	return maxTS, mineErr
}

// oneLine collapses a body of text to a single line for a compact excerpt.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// capBytes truncates s to at most maxBytes bytes on a rune boundary,
// appending "…" when truncated.
func capBytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !isRuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }
