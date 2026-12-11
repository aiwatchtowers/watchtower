package specreview

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/reviewdiff"
	"watchtower/internal/sessionfeed"
)

// Input caps: the document is never cut; everything else is bounded so the
// whole message stays well inside the provider's input.
const (
	// MaxConversationRunes bounds the conversation block; the newest
	// entries are kept.
	MaxConversationRunes = 120_000

	maxMockupBytes      = 200 << 10 // one linked mockup
	maxMockupsBytes     = 600 << 10 // all mockups together
	maxStyleGuideBytes  = 200 << 10
	maxSpecBytes        = 1 << 20 // a plan's spec
	maxPrevDocRunes     = 300_000 // the previous round's document
	maxSourceAsks       = 100     // answered asks, newest kept
	styleGuidePath      = "docs/design/desktop-style-guide.md"
	dataLine            = "=== DATA ==="
	blockIndent         = "  "
	conversationHeadLen = len("<<<conversation\n")
)

var (
	// mockupLink finds a link to a committed mockup, written from the repo
	// root or relative to the document (../../design/mockups/…).
	mockupLink = regexp.MustCompile(`[A-Za-z0-9._/-]*design/mockups/[A-Za-z0-9._/-]+`)
	// screenWord marks a document or target that involves a screen.
	screenWord = regexp.MustCompile(`(?i)\b(screens?|swiftui|buttons?|sheets?|mockups?|watchtowerdesktop)\b`)
	// planSpecLine is a plan's header line naming its spec.
	planSpecLine = regexp.MustCompile(`(?m)^\*\*Spec:\*\*[ \t]*(.+)$`)
	// specPathText finds a spec path in free text (the target intent).
	specPathText = regexp.MustCompile(`[A-Za-z0-9._/-]*specs/[A-Za-z0-9._/-]+\.md|[A-Za-z0-9._/-]+-design\.md`)
	backticked   = regexp.MustCompile("`([^`]+)`")
	mdLinkTarget = regexp.MustCompile(`\]\(([^)\s]+)\)`)
)

// inputs accumulates the blocks of the user message, the quote sources and
// the notes.
type inputs struct {
	blocks []string
	src    Sources
	notes  []string
	// answered is the workbench's answered asks, snapshots left out, read
	// once (answeredAsks) for the conversation's ask answers and the asks
	// block.
	answered     []db.OwnerAsk
	answeredRead bool
	// refAt is when each conversation entry was said, each ask answered
	// and each comment written, by ref; a ref with no known time is absent.
	refAt map[string]time.Time
}

// stamp records when ref's source was written (an RFC 3339 time from the
// database); a time that does not parse is left out.
func (in *inputs) stamp(ref, at string) {
	if t, err := time.Parse(time.RFC3339, at); err == nil {
		in.refAt[ref] = t
	}
}

// answeredAsks is the workbench's answered and delivered asks (no
// automation's), without their document snapshots, read on first use.
func (in *inputs) answeredAsks(d *db.DB, workbenchID int64) ([]db.OwnerAsk, error) {
	if in.answeredRead {
		return in.answered, nil
	}
	list, err := d.ListOwnerAsks(workbenchID, db.OwnerAskFilter{
		Statuses: []string{"answered", "delivered"}, ExcludeAutomation: true,
	})
	if err != nil {
		return nil, fmt.Errorf("listing answered asks: %w", err)
	}
	in.answered, in.answeredRead = list, true
	return list, nil
}

func (in *inputs) note(format string, args ...any) {
	in.notes = append(in.notes, fmt.Sprintf(format, args...))
}

// add fences body as data: every body line is indented, so no data line can
// close the block or open another.
func (in *inputs) add(head, body string) {
	in.blocks = append(in.blocks, fence(head, body))
}

func fence(head, body string) string {
	return "<<<" + head + "\n" + indentLines(body, blockIndent) + ">>>\n"
}

// indentLines prefixes every non-empty line and ends the text with a newline.
func indentLines(s, prefix string) string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) != "" {
			lines[i] = prefix + strings.TrimRight(l, "\r")
		} else {
			lines[i] = ""
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

// BuildInputs assembles what the reviewer reads: the quote sources, the user
// message (the data line, then one fenced block per input) and the notes on
// what was trimmed or could not be read. Files are read through os.Root on
// folder, so nothing outside it is opened. Only a database error fails.
func BuildInputs(ctx context.Context, d Deps, ask *db.OwnerAsk, folder string) (Sources, string, []string, error) {
	in := &inputs{src: Sources{
		Doc: ask.DocSnapshot, Folder: folder,
		Conversation: map[string]string{}, Asks: map[string]string{}, Comments: map[string]string{},
		OwnerWords: map[string][]string{},
	}, refAt: map[string]time.Time{}}
	t := DocType(ask.DocType)

	var root *os.Root
	if r, err := os.OpenRoot(folder); err == nil {
		root = r
		defer func() { _ = r.Close() }()
	} else {
		in.note("the folder could not be opened, no files read: %v", err)
	}

	target, parent, err := in.target(d.DB, ask)
	if err != nil {
		return Sources{}, "", nil, err
	}
	mockups := mockupPaths(ask.DocSnapshot)
	design := len(mockups) > 0 || screenWord.MatchString(ask.DocSnapshot) ||
		(target != nil && screenWord.MatchString(target.Text+"\n"+target.Intent))

	if err := in.setLoopRound(d.DB, ask); err != nil {
		return Sources{}, "", nil, err
	}
	in.add("review", reviewHeader(ask, t, design, in.src.LoopRound))
	in.add("document", ask.DocSnapshot)
	in.conversation(ctx, d, ask)
	if err := in.asks(d.DB, ask); err != nil {
		return Sources{}, "", nil, err
	}
	in.targetBlock(target, parent)
	if target != nil {
		if err := in.comments(d.DB, ask); err != nil {
			return Sources{}, "", nil, err
		}
	}
	if t == Plan {
		in.planSpec(root, ask.DocSnapshot, target)
	}
	if err := in.previous(d.DB, ask); err != nil {
		return Sources{}, "", nil, err
	}
	if err := in.closed(d.DB, ask); err != nil {
		return Sources{}, "", nil, err
	}
	in.mockups(root, mockups)
	if design {
		in.styleGuide(root)
	}
	in.lenses(folder)
	if len(in.notes) > 0 {
		in.add("notes", "- "+strings.Join(in.notes, "\n- "))
	}
	return in.src, dataLine + "\n\n" + strings.Join(in.blocks, "\n"), in.notes, nil
}

// reviewHeader renders the review block. loopRound is Sources.LoopRound: a
// loop round under the open-ended rules gets a "loop_round: N" line, so the
// prompt's round-2 and round-3 rules can be applied; any other review has none.
func reviewHeader(ask *db.OwnerAsk, t DocType, design bool, loopRound int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "doc_type: %s\npath: %s\ntitle: %s\n", t, ask.DocPath, ask.Title)
	if loopRound > 0 {
		fmt.Fprintf(&b, "loop_round: %d\n", loopRound)
	}
	if s := strings.TrimSpace(ask.Summary); s != "" {
		fmt.Fprintf(&b, "summary: %s\n", s)
	}
	if s := strings.TrimSpace(ask.Changes); s != "" {
		fmt.Fprintf(&b, "changes since the previous round: %s\n", s)
	}
	b.WriteString("chapters:\n")
	decisions := "absent"
	for _, c := range Chapters(ask.DocSnapshot, t) {
		fmt.Fprintf(&b, "  %s %s\n", c.Key, c.Heading)
		if isDecisionsHeading(c.Heading) {
			decisions = "present"
		}
	}
	// A plan keeps no Decisions section (its agreements come from its
	// spec), so it is never told whether it has one.
	if t != Plan {
		fmt.Fprintf(&b, "decisions_section: %s\n", decisions)
	}
	lens := "inactive"
	if design {
		lens = "active"
	}
	fmt.Fprintf(&b, "design_lens: %s\n", lens)
	return b.String()
}

// conversation renders the session's owner lines, agent text and ask
// answers, newest kept within MaxConversationRunes.
func (in *inputs) conversation(ctx context.Context, d Deps, ask *db.OwnerAsk) {
	if !ask.SessionID.Valid || d.Feed == nil {
		in.note("no session conversation: the ask has no session")
		return
	}
	entries, err := d.Feed(ctx, ask.SessionID.Int64)
	if err != nil {
		in.note("conversation not read: %v", err)
		return
	}
	var heads, refs, texts []string
	byRef := map[string]sessionfeed.Entry{}
	for _, e := range entries {
		if strings.TrimSpace(e.Text) == "" {
			continue
		}
		var head string
		switch e.Kind {
		case sessionfeed.KindOwner, sessionfeed.KindAgent:
			head = string(e.Kind)
		case sessionfeed.KindAskAnswer:
			head = fmt.Sprintf("ask_answer ask #%d %s", e.AskID, oneLineText(e.Title))
		default:
			continue
		}
		ref := "entry:" + e.ID
		if !e.At.IsZero() {
			head += " " + e.At.UTC().Format(time.RFC3339)
		}
		heads, refs, texts = append(heads, "["+ref+"] "+head), append(refs, ref), append(texts, e.Text)
		byRef[ref] = e
	}
	items := make([]string, len(texts))
	for i := range texts {
		items[i] = convItem(heads[i], texts[i])
	}
	budget, first := MaxConversationRunes-conversationHeadLen-len(">>>\n"), len(items)
	for first > 0 {
		n := utf8.RuneCountInString(items[first-1])
		if n > budget {
			break
		}
		budget -= n
		first--
	}
	if first == len(items) && first > 0 {
		// The newest entry alone is over the cap: keep its beginning.
		last := first - 1
		texts[last], items[last] = cutToFit(heads[last], texts[last], budget)
		first = last
		in.note("conversation trimmed: the newest entry was cut to %d characters", utf8.RuneCountInString(texts[last]))
	}
	if first > 0 {
		in.note("conversation trimmed to the last %d of %d entries", len(items)-first, len(items))
	}
	answered := map[int64]db.OwnerAsk{}
	if slices.ContainsFunc(refs[first:], func(r string) bool { return byRef[r].Kind == sessionfeed.KindAskAnswer }) {
		list, err := in.answeredAsks(d.DB, ask.WorkbenchID)
		if err != nil {
			in.note("ask answers' owner words not read: %v", err)
		}
		for _, a := range list {
			answered[a.ID] = a
		}
	}
	for i := first; i < len(items); i++ {
		in.src.Conversation[refs[i]] = texts[i]
		if at := byRef[refs[i]].At; !at.IsZero() {
			in.refAt[refs[i]] = at
		}
		if e := byRef[refs[i]]; e.Kind == sessionfeed.KindOwner {
			in.src.OwnerWords[refs[i]] = []string{texts[i]}
		} else if e.Kind == sessionfeed.KindAskAnswer {
			// The entry carries the rendered ask, the agent's questions
			// included: only the stored answer's own texts are the owner's.
			in.src.OwnerWords[refs[i]] = askOwnerWords(answered, e.AskID)
		}
	}
	// Items are already indented: fence them as they are.
	in.blocks = append(in.blocks, "<<<conversation\n"+strings.Join(items[first:], "")+">>>\n")
}

// convItem is one conversation entry as fenced: its head line, then its text
// one level deeper.
func convItem(head, text string) string {
	return indentLines(head+"\n"+indentLines(text, blockIndent), blockIndent)
}

// cutToFit cuts text from its end until its item fits budget runes.
func cutToFit(head, text string, budget int) (string, string) {
	r := []rune(text)
	for {
		item := convItem(head, string(r))
		over := utf8.RuneCountInString(item) - budget
		if over <= 0 || len(r) == 0 {
			return string(r), item
		}
		r = r[:max(0, len(r)-over)]
	}
}

// asks renders the answered asks of the session and of the target (not the
// ask under review, no automation's), newest maxSourceAsks kept.
func (in *inputs) asks(d *db.DB, ask *db.OwnerAsk) error {
	list, err := in.answeredAsks(d, ask.WorkbenchID)
	if err != nil {
		return err
	}
	var picked []db.OwnerAsk
	for _, a := range list {
		sameSession := ask.SessionID.Valid && a.SessionID == ask.SessionID
		sameTarget := ask.TargetID.Valid && a.TargetID == ask.TargetID
		if a.ID != ask.ID && (sameSession || sameTarget) {
			picked = append(picked, a)
		}
	}
	slices.SortFunc(picked, func(a, b db.OwnerAsk) int { return cmp.Compare(a.ID, b.ID) })
	if len(picked) > maxSourceAsks {
		in.note("asks trimmed to the newest %d of %d", maxSourceAsks, len(picked))
		picked = picked[len(picked)-maxSourceAsks:]
	}
	var b strings.Builder
	for _, a := range picked {
		text, answer, err := asks.RenderStored(a.Kind, a.DocType, a.Payload, a.Answer)
		if err != nil {
			in.note("ask #%d left out: %v", a.ID, err)
			continue
		}
		ref := "ask:" + strconv.FormatInt(a.ID, 10)
		in.src.Asks[ref] = text
		in.src.OwnerWords[ref] = ownerAnswerWords(answer)
		in.stamp(ref, a.AnsweredAt)
		fmt.Fprintf(&b, "[%s] %s %q answered %s\n%s", ref, a.Kind, oneLineText(a.Title), a.AnsweredAt, indentLines(text, blockIndent))
	}
	if b.Len() > 0 {
		in.add("asks", b.String())
	}
	return nil
}

// ownerAnswerWords is what the owner wrote or picked in an answer: the
// chosen labels and free answers, the check notes, the comment bodies and the
// note. The questions, check items, quoted document text and the dismissal
// line are the agent's (or Watchtower's) words.
func ownerAnswerWords(a asks.Answer) []string {
	var out []string
	add := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	for _, q := range a.Answers {
		for _, l := range q.Labels {
			add(l)
		}
		add(q.Other)
	}
	for _, c := range a.Checklist {
		add(c.Note)
	}
	for _, c := range a.Comments {
		add(c.Body)
	}
	add(a.Note)
	return out
}

// askOwnerWords is ownerAnswerWords of an answered ask of the workbench
// (answered, from answeredAsks); an ask that is gone, open or unreadable has
// no owner words.
func askOwnerWords(answered map[int64]db.OwnerAsk, askID int64) []string {
	a, ok := answered[askID]
	if !ok {
		return nil
	}
	_, answer, err := asks.RenderStored(a.Kind, a.DocType, a.Payload, a.Answer)
	if err != nil {
		return nil
	}
	return ownerAnswerWords(answer)
}

// target loads the ask's target and its parent; a target that is gone is a
// note, not a failure.
func (in *inputs) target(d *db.DB, ask *db.OwnerAsk) (target, parent *db.Target, err error) {
	if !ask.TargetID.Valid {
		return nil, nil, nil
	}
	if target, err = d.GetTargetByID(int(ask.TargetID.Int64)); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			in.note("the ask's target #%d is gone", ask.TargetID.Int64)
			return nil, nil, nil
		}
		return nil, nil, err
	}
	if target.ParentID.Valid {
		if parent, err = d.GetTargetByID(int(target.ParentID.Int64)); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return target, nil, nil
			}
			return nil, nil, err
		}
	}
	return target, parent, nil
}

func (in *inputs) targetBlock(target, parent *db.Target) {
	if target == nil {
		return
	}
	var b, src strings.Builder
	fmt.Fprintf(&b, "[target] #%d %s\n", target.ID, target.Text)
	src.WriteString(target.Text + "\n")
	if s := strings.TrimSpace(target.Intent); s != "" {
		b.WriteString("intent:\n" + indentLines(s, blockIndent))
		src.WriteString(s + "\n")
	}
	if parent != nil {
		fmt.Fprintf(&b, "parent group: #%d %s\n", parent.ID, parent.Text)
		src.WriteString(parent.Text + "\n")
		if s := strings.TrimSpace(parent.Intent); s != "" {
			b.WriteString("parent intent:\n" + indentLines(s, blockIndent))
			src.WriteString(s + "\n")
		}
	}
	in.src.Target = src.String()
	in.add("target", b.String())
}

func (in *inputs) comments(d *db.DB, ask *db.OwnerAsk) error {
	list, err := d.ListWorkbenchComments(db.WorkbenchCommentFilter{WorkbenchID: ask.WorkbenchID, TargetID: ask.TargetID.Int64})
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, c := range list {
		ref := "comment:" + strconv.FormatInt(c.ID, 10)
		in.src.Comments[ref] = c.Body
		in.stamp(ref, c.CreatedAt)
		if c.Author == "owner" {
			in.src.OwnerWords[ref] = []string{c.Body}
		}
		fmt.Fprintf(&b, "[%s] %s %s\n%s", ref, c.Author, c.CreatedAt, indentLines(c.Body, blockIndent))
	}
	if b.Len() > 0 {
		in.add("comments", b.String())
	}
	return nil
}

// planSpec reads the spec a plan names on its **Spec:** line, else on its
// target, from inside the folder.
func (in *inputs) planSpec(root *os.Root, doc string, target *db.Target) {
	path := ""
	if m := planSpecLine.FindStringSubmatch(doc); m != nil {
		path = firstPath(m[1])
	} else if target != nil {
		path = specPathText.FindString(target.Intent + "\n" + target.Text)
	}
	if path == "" {
		in.note("plan's spec not found: no **Spec:** line and no spec path on the target")
		return
	}
	if root == nil {
		in.note("plan's spec not found: %s", path)
		return
	}
	data, err := readRootFile(root, path, maxSpecBytes)
	if err != nil {
		in.note("plan's spec not found: %s", path)
		return
	}
	in.src.Spec = data
	in.add("spec "+safeHead(path), data)
}

// firstPath is the path a **Spec:** line names: its first backticked span,
// else its first markdown link target, else its first word.
func firstPath(s string) string {
	if m := backticked.FindStringSubmatch(s); m != nil {
		return strings.TrimSpace(m[1])
	}
	if m := mdLinkTarget.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	if f := strings.Fields(s); len(f) > 0 {
		return strings.TrimRight(f[0], ".,;:")
	}
	return ""
}

// previous renders a re-round's previous document, the previous findings
// (an author loop's round 2+: the open items with the author's replies) and
// the owner's comments on it (PrevComments, what resolved[] may quote). It
// sets the drift guards' baseline: PrevDoc, and NewRefs, the sources written
// after the previous ask was filed.
func (in *inputs) previous(d *db.DB, ask *db.OwnerAsk) error {
	if !ask.PreviousAskID.Valid {
		return nil
	}
	prev, err := d.GetOwnerAsk(ask.WorkbenchID, ask.PreviousAskID.Int64)
	if errors.Is(err, db.ErrAskNotFound) {
		in.note("the previous round's ask #%d is gone", ask.PreviousAskID.Int64)
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the previous ask #%d: %w", ask.PreviousAskID.Int64, err)
	}
	doc := prev.DocSnapshot
	// The drift guards compare the whole previous document: only the
	// prompt's copy is trimmed, so a long document's tail is not "changed".
	in.src.PrevDoc = prev.DocSnapshot
	if utf8.RuneCountInString(doc) > maxPrevDocRunes {
		doc = string([]rune(doc)[:maxPrevDocRunes])
		in.note("the previous round's document was trimmed to %d characters", maxPrevDocRunes)
	}
	in.add("previous_round ask:"+strconv.FormatInt(prev.ID, 10), doc)
	if since, err := time.Parse(time.RFC3339, prev.CreatedAt); err == nil {
		in.src.NewRefs = map[string]bool{}
		for ref, at := range in.refAt {
			if at.After(since) {
				in.src.NewRefs[ref] = true
			}
		}
	} else {
		in.note("the previous round's ask #%d has no readable filing time: no source counts as new", prev.ID)
	}
	seed, seedNotes, err := SeedOf(d, ask)
	if err != nil {
		return err
	}
	in.notes = append(in.notes, seedNotes...)
	loop, err := loopRound(d, ask.ID)
	if err != nil {
		return fmt.Errorf("reading the loop round of ask #%d: %w", ask.ID, err)
	}
	switch {
	case seed != nil:
		// Round 1 of a loop after the owner's Request changes: the owner's
		// items are what this round's verdicts settle.
		in.openItems(prev.ID, seed, nil, true)
	case loop != nil:
		if err := in.previousOpenItems(d, prev.ID, loop.Replies); err != nil {
			return err
		}
	default:
		if err := in.previousFindings(d, prev.ID); err != nil {
			return err
		}
	}
	if prev.Status != "answered" && prev.Status != "delivered" {
		return nil
	}
	_, answer, err := asks.RenderStored(prev.Kind, prev.DocType, prev.Payload, prev.Answer)
	if err != nil {
		in.note("the previous round's answer left out: %v", err)
		return nil
	}
	var b strings.Builder
	for i, c := range answer.Comments {
		in.src.PrevComments = append(in.src.PrevComments, c.Body)
		fmt.Fprintf(&b, "[prev:%d] under %q\n", i+1, oneLineText(c.Heading))
		if q := strings.TrimSpace(c.Quote); q != "" {
			b.WriteString("  on the text:\n" + indentLines(q, "    "))
		}
		b.WriteString("  comment:\n" + indentLines(c.Body, "    "))
	}
	if b.Len() > 0 {
		in.add("previous_comments", b.String())
	}
	return nil
}

// closed fills the chain's closed list and known keys and renders the list,
// one line per item, as what is already decided.
func (in *inputs) closed(d *db.DB, ask *db.OwnerAsk) error {
	st, notes, err := readChain(d, ask.ID)
	if err != nil {
		return err
	}
	in.notes = append(in.notes, notes...)
	in.src.Closed, in.src.KnownKeys = st.closed, st.known
	var b strings.Builder
	for _, it := range st.closed {
		line := fmt.Sprintf("[%s] %s: %s", oneLineText(it.Key), it.Kind, oneLineText(it.WhereQuote))
		b.WriteString(strings.TrimRight(line, " ") + "\n")
	}
	if b.Len() > 0 {
		in.add("closed_items", b.String())
	}
	return nil
}

// setLoopRound sets LoopRound: the round of the ask's review row when that row
// is in an author loop under LoopRulesOpen, else 0 (a loop under the legacy
// rules keeps the Parse it started with: no drift guards).
func (in *inputs) setLoopRound(d *db.DB, ask *db.OwnerAsk) error {
	row, err := d.GetSpecReview(ask.ID)
	if errors.Is(err, db.ErrSpecReviewNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the review of ask #%d: %w", ask.ID, err)
	}
	if row.Loop == "author" && row.LoopRules >= LoopRulesOpen {
		in.src.LoopRound = row.Round
	}
	return nil
}

// loopRound is the ask's review row when it is round 2 or later of an author
// loop, else nil.
func loopRound(d *db.DB, askID int64) (*db.SpecReview, error) {
	row, err := d.GetSpecReview(askID)
	if errors.Is(err, db.ErrSpecReviewNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if row.Loop != "author" || row.Round < 2 {
		return nil, nil
	}
	return row, nil
}

// previousOpenItems renders the previous round's open items of an author loop
// with the author's reply to each (a missing reply is fixed), one line each:
// the keys a verdict may name (PrevOpenKeys).
func (in *inputs) previousOpenItems(d *db.DB, prevID int64, repliesJSON string) error {
	in.src.PrevOpenKeys = map[string]bool{}
	row, err := d.GetSpecReview(prevID)
	if errors.Is(err, db.ErrSpecReviewNotFound) {
		in.note("the previous round's review is gone")
		return nil
	}
	if err != nil {
		return err
	}
	_, open, err := decodeLoop(row)
	if err != nil {
		in.note("the previous round's open items left out: %v", err)
		return nil
	}
	replies, err := decodeReplies(repliesJSON)
	if err != nil {
		in.note("the author's replies left out: %v", err)
	}
	in.openItems(prevID, open, replies, false)
	return nil
}

// openItems renders the open items a round's verdicts settle, with the
// author's reply to each (a missing reply is fixed), one line each, and
// makes their keys the ones a verdict may name (PrevOpenKeys). With owner,
// the items are the owner's (SeedOf) and each line also says what the owner
// asked for.
func (in *inputs) openItems(prevID int64, open []AuthorItem, replies []Reply, owner bool) {
	in.src.PrevOpenKeys = map[string]bool{}
	replyOf := map[string]Reply{}
	for _, rp := range replies {
		replyOf[rp.Key] = rp
	}
	var b strings.Builder
	for _, it := range open {
		in.src.PrevOpenKeys[it.Key] = true
		fmt.Fprintf(&b, "[%s] %s: %s — ", oneLineText(it.Key), it.Kind, oneLineText(it.Text))
		if owner && strings.TrimSpace(it.Note) != "" {
			b.WriteString("owner asked: " + oneLineText(it.Note) + " — ")
		}
		b.WriteString("author: ")
		rp, ok := replyOf[it.Key]
		switch {
		case ok && rp.Reply == ReplyDisagree:
			b.WriteString("disagree: " + oneLineText(rp.Note))
		case ok && strings.TrimSpace(rp.Note) != "":
			b.WriteString("fixed (" + oneLineText(rp.Note) + ")")
		default:
			b.WriteString("fixed")
		}
		b.WriteString("\n")
	}
	if b.Len() > 0 {
		in.add("previous_open_items ask:"+strconv.FormatInt(prevID, 10), b.String())
	}
}

// previousFindings renders the previous round's stored reviewer result, when
// that review is done, so the reviewer can tell what changed.
func (in *inputs) previousFindings(d *db.DB, prevID int64) error {
	row, err := d.GetSpecReview(prevID)
	if errors.Is(err, db.ErrSpecReviewNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if row.Status != "done" || row.Result == "" {
		return nil
	}
	var r Result
	if err := json.Unmarshal([]byte(row.Result), &r); err != nil {
		in.note("the previous round's findings left out: %v", err)
		return nil
	}
	var b strings.Builder
	b.WriteString("summary: " + oneLineText(r.Summary) + "\n")
	for _, a := range r.Agreements {
		fmt.Fprintf(&b, "- agreement [%s] %s", a.Status, oneLineText(a.Text))
		if a.Note != "" {
			b.WriteString(" — " + oneLineText(a.Note))
		}
		b.WriteString("\n")
	}
	for _, x := range r.DecidedAlone {
		fmt.Fprintf(&b, "- decided alone: %s\n", oneLineText(x.Text))
	}
	for _, x := range r.BlindSpots {
		fmt.Fprintf(&b, "- blind spot: %s\n", oneLineText(x.Text))
	}
	for _, c := range r.Checks {
		if c.Answer == "concern" {
			fmt.Fprintf(&b, "- concern (%s, %s): %s\n", c.Lens, c.Chapter, oneLineText(c.Note))
		}
	}
	in.add("previous_findings ask:"+strconv.FormatInt(prevID, 10), b.String())
	return nil
}

// mockupPaths lists the docs/design/mockups/ paths doc links, in order, once.
func mockupPaths(doc string) []string {
	var out []string
	for _, m := range mockupLink.FindAllString(doc, -1) {
		p := "docs/" + m[strings.Index(m, "design/mockups/"):]
		p = strings.TrimRight(p, "./,")
		if p != "docs/design/mockups" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

func (in *inputs) mockups(root *os.Root, paths []string) {
	if root == nil {
		return
	}
	total := 0
	for _, p := range paths {
		if total >= maxMockupsBytes {
			in.note("mockup not read, %d KB of mockups already included: %s", maxMockupsBytes>>10, p)
			continue
		}
		data, err := readRootFile(root, p, int64(min(maxMockupBytes, maxMockupsBytes-total)))
		if err != nil {
			in.note("mockup not read: %s (%v)", p, err)
			continue
		}
		total += len(data)
		in.add("mockup "+safeHead(p), data)
	}
}

func (in *inputs) styleGuide(root *os.Root) {
	if root == nil {
		return
	}
	data, err := readRootFile(root, styleGuidePath, maxStyleGuideBytes)
	if err != nil {
		in.note("style guide not read: %v", err)
		return
	}
	in.add("style_guide "+styleGuidePath, data)
}

// lenses passes every lens of the folder (built-in and .watchtower/review.md).
func (in *inputs) lenses(folder string) {
	lenses, notes := reviewdiff.LoadLenses(folder)
	in.notes = append(in.notes, notes...)
	var b strings.Builder
	for _, l := range lenses {
		fmt.Fprintf(&b, "[%s] %s\n", l.ID, oneLineText(l.Name))
		for _, it := range l.Items {
			b.WriteString("  - " + oneLineText(it.Text) + "\n")
		}
	}
	if b.Len() > 0 {
		in.add("lenses", b.String())
	}
}

var errTooLarge = errors.New("too large")

// readRootFile reads rel under root: a regular file only (a FIFO is opened
// non-blocking and refused), at most limit bytes, as valid UTF-8 text.
func readRootFile(root *os.Root, rel string, limit int64) (string, error) {
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", errors.New("not a regular file")
	}
	if st.Size() > limit {
		return "", errTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return "", err
	}
	if int64(len(data)) > limit {
		return "", errTooLarge
	}
	return strings.ToValidUTF8(string(data), "�"), nil
}

// safeHead keeps a block head on one line of path characters.
func safeHead(p string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '>' || r == '<' {
			return -1
		}
		return r
	}, p)
}

func oneLineText(s string) string { return Normalize(s) }
