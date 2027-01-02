package digest

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/google/jsonschema-go/jsonschema"
)

// RawSource is a kind of raw text the owner can keep on this Mac. The strings
// are the values of the ai.local_only.sources setting.
type RawSource string

const (
	RawSlack    RawSource = "slack"
	RawEmail    RawSource = "email"
	RawMeetings RawSource = "meetings"
)

// ReplyKind says what a local model must answer with.
type ReplyKind string

const (
	ReplySchema ReplyKind = "schema" // JSON by the schema of the call's parser
	ReplyText   ReplyKind = "text"   // free text
	ReplyRecipe ReplyKind = "recipe" // the recipe's own schema, else free text
)

// LimitKind says when a local call's failing item is passed over.
type LimitKind string

const (
	LimitExisting LimitKind = "existing" // the pipeline's own attempt limit
	LimitThree    LimitKind = "three"    // three attempts, counted for local calls only
	LimitOnce     LimitKind = "once"     // runs once: there is no queue to hold up
)

// LocalCall is one AI call's row: the raw sources its prompt may hold and,
// when there are any, how a local model runs it. A row with no raw source
// stays in the cloud and says Why.
type LocalCall struct {
	Raw       []RawSource
	Why       string
	Reply     ReplyKind
	Reasoning bool
	Limit     LimitKind
}

// mediaDescribeSource is the one call whose raw source depends on the item it
// works, so it is told by WithRawSources.
const mediaDescribeSource = "media.describe"

// localCalls is the single "AI call → raw data it may send" table. An empty
// Raw is a privacy promise: read the call's prompt builder before writing one.
var localCalls = map[string]LocalCall{
	// Raw Slack messages.
	"digest.channel":                {Raw: []RawSource{RawSlack}, Reply: ReplySchema, Limit: LimitThree},
	"digest.channel_batch":          {Raw: []RawSource{RawSlack}, Reply: ReplySchema, Limit: LimitThree},
	"tracks.extract_batch":          {Raw: []RawSource{RawSlack}, Reply: ReplySchema, Limit: LimitExisting},
	"people.reduce":                 {Raw: []RawSource{RawSlack}, Reply: ReplySchema, Limit: LimitExisting},
	"inbox.style_sample":            {Raw: []RawSource{RawSlack}, Reply: ReplyText, Limit: LimitOnce},
	"memory.extract_episodes":       {Raw: []RawSource{RawSlack}, Reply: ReplySchema, Limit: LimitExisting},
	"memory.extract_episodes_batch": {Raw: []RawSource{RawSlack}, Reply: ReplySchema, Limit: LimitExisting},
	"memory.render_channel_digest":  {Raw: []RawSource{RawSlack}, Reply: ReplySchema, Limit: LimitOnce},
	"reactioncmd.command":           {Raw: []RawSource{RawSlack}, Reply: ReplySchema, Limit: LimitThree},

	// Raw mail.
	"memory.extract_email_episodes": {Raw: []RawSource{RawEmail}, Reply: ReplySchema, Limit: LimitThree},
	"ideas.digest_email":            {Raw: []RawSource{RawEmail}, Reply: ReplySchema, Limit: LimitThree},

	// Transcripts.
	"meeting.recap":    {Raw: []RawSource{RawMeetings}, Reply: ReplySchema, Reasoning: true, Limit: LimitOnce},
	"meeting.notes":    {Raw: []RawSource{RawMeetings}, Reply: ReplyText, Reasoning: true, Limit: LimitOnce},
	"meeting.chapters": {Raw: []RawSource{RawMeetings}, Reply: ReplySchema, Reasoning: true, Limit: LimitOnce},
	"meeting.followup": {Raw: []RawSource{RawMeetings}, Reply: ReplyText, Reasoning: true, Limit: LimitOnce},

	// Inbox snippets or pasted messages: Slack and mail.
	"meeting.prep": {Raw: []RawSource{RawSlack, RawEmail}, Reply: ReplySchema, Reasoning: true, Limit: LimitOnce},
	// inbox.setup holds names and addresses only, which LOCAL-01 does not count
	// as raw text; the owner still keeps them on this Mac when either source is
	// ticked (quiet start spec §1.5).
	"inbox.setup": {Raw: []RawSource{RawSlack, RawEmail}, Reply: ReplySchema, Limit: LimitOnce},
	SourceLight:   {Raw: []RawSource{RawSlack, RawEmail}, Reply: ReplySchema, Limit: LimitExisting},

	// Images come from Slack or mail, or from places with nothing raw; the
	// media pass names the item's source (WithRawSources).
	mediaDescribeSource: {Raw: []RawSource{RawSlack, RawEmail}, Reply: ReplySchema, Limit: LimitExisting},

	// Inbox snippets, plus what a recipe made: a watch recipe hands its scan
	// extra material and an instruction, which the shortlist reads too, and the
	// briefing reads automation outputs. A recipe can read transcripts, so any of
	// these texts may hold them.
	"briefing.daily":        {Raw: []RawSource{RawSlack, RawEmail, RawMeetings}, Reply: ReplySchema, Limit: LimitExisting},
	"customtrack.shortlist": {Raw: []RawSource{RawSlack, RawEmail, RawMeetings}, Reply: ReplySchema, Limit: LimitOnce},
	"customtrack.run":       {Raw: []RawSource{RawSlack, RawEmail, RawMeetings}, Reply: ReplySchema, Limit: LimitExisting},

	// Material of every source.
	"catchup.compose":       {Raw: []RawSource{RawSlack, RawEmail, RawMeetings}, Reply: ReplySchema, Limit: LimitOnce},
	"ideas.consolidate":     {Raw: []RawSource{RawSlack, RawEmail, RawMeetings}, Reply: ReplySchema, Limit: LimitThree},
	"automation.llm":        {Raw: []RawSource{RawSlack, RawEmail, RawMeetings}, Reply: ReplyRecipe, Limit: LimitOnce},
	"automation.llm.strong": {Raw: []RawSource{RawSlack, RawEmail, RawMeetings}, Reply: ReplyRecipe, Limit: LimitOnce},

	// Nothing raw: made from what other calls already wrote.
	"people.batch":          {Why: "message counts, situations written by digests and Jira delivery numbers; only people.reduce adds the person's messages"},
	"people.team":           {Why: "finished people cards"},
	"digest.daily":          {Why: "finished channel digests and the texts of active tracks"},
	"digest.weekly":         {Why: "finished daily digests"},
	"digest.period":         {Why: "finished digests"},
	"memory.render_map":     {Why: "titles and Current lines of memory pages, episode titles, belief statements"},
	"memory.revise_beliefs": {Why: "belief statements, the Story and Outcome lines of memory episodes, the owner's own chat statements, without those a local model answered while a source is ticked"},
	"memory.reflect":        {Why: "titles and revision counts of memory pages and beliefs"},
	"memory.entity_rewrite": {Why: "a memory page and the Story and Outcome lines of its episodes"},
	"day_plan.generate":     {Why: "briefing items, targets, calendar, Jira and Linear issues, people cards, open loops of memory pages, the previous plan"},
	"targets.link":          {Why: "texts of targets"},
	"targets.next_step":     {Why: "a target with its checklist and notes, and the owner's chat about it; the turns a local model answered are left out while a source is ticked; an earlier cloud answer may quote raw content, an exception the design states openly"},
	"tasks.generate":        {Why: "the owner's request and a track's or a digest's summary"},
	"tasks.update":          {Why: "a target and the owner's instruction"},
	"customtrack.compose":   {Why: "the owner's request and the linked target's text"},
	"catchup.learn":         {Why: "a finished recap topic, ids and the owner's comment; an inbox item's label is its trigger type"},

	// Nothing raw: the owner's own text, or a source outside the three.
	"meeting.extract_topics": {Why: "text the owner pasted"},
	"ideas.digest_jira":      {Why: "Jira and Linear issues and comments, outside the three sources"},
	"prompts.tune":           {Why: "a prompt template and the owner's feedback comments or instructions"},
	"probe":                  {Why: "a fixed connection test"},

	// Nothing raw: chats, sessions, code and documents. The tools a chat or an
	// agent reads with hide raw content of a ticked source themselves.
	"chat.title":               {Why: "the first exchange of a chat, or the owner's message alone when a local model answered it and a source is ticked; an earlier cloud answer may quote raw content, an exception the design states openly"},
	"terminal.title":           {Why: "the owner's messages of a terminal session"},
	"ask":                      {Why: "the owner's question and digest summaries; the command itself refuses while a source is ticked"},
	"instructions.suggest":     {Why: "the owner's lines in sessions and chats, the current instructions and earlier suggestions; chat lines a local model answered are left out while a source is ticked; other earlier chat text may quote raw content, an exception the design states openly"},
	"coach.propose":            {Why: "the owner's instructions, the owner's lines in sessions and chats, signals from asks and code reviews; chat lines a local model answered are left out while a source is ticked; other earlier chat and session text may quote raw content, an exception the design states openly"},
	"workbench.ask_guard":      {Why: "an agent's last message in a session; agent text may quote raw content, an exception the design states openly"},
	"workbench.spec_review":    {Why: "a spec or a plan with its earlier rounds, the session's owner and agent lines, answered asks, the target with its comments, and files of the folder (spec, mockups, style guide, review lenses); earlier session text may quote raw content, an exception the design states openly"},
	"workbench.review_lessons": {Why: "the owner's comments on code reviews"},
	"review.overview":          {Why: "a code diff, agent notes and targets"},
	"review.chapters":          {Why: "a code diff and agent notes"},
	"review.summary":           {Why: "chapter descriptions of a code diff and targets"},
	"watchman.decide":          {Why: "a session's question or a call it was stopped at, the owner's past decisions and instructions; what a session writes may quote raw content it read earlier, an exception the design states openly"},
	"watchman.judge":           {Why: "a session's question with its answers, or a goal with its commits, test runs and reviews; earlier session text may quote raw content, an exception the design states openly"},
	"watchman.label":           {Why: "the owner's past decisions in sessions"},
	"watchman.profile":         {Why: "the owner's past decisions in sessions"},
	"watchman.draft":           {Why: "a target's text, or a session's title and first prompt, with the session's targets, plan task titles, latest prompts and last report; earlier session text may quote raw content, an exception the design states openly"},
	"watchman.relevance":       {Why: "a target and a git log"},
}

// LocalCallFor returns the row of the call tagged tag; false when it has none.
func LocalCallFor(tag string) (LocalCall, bool) {
	c, ok := localCalls[tag]
	c.Raw = slices.Clone(c.Raw)
	return c, ok
}

// LocalCallTags returns the tag of every row, sorted.
func LocalCallTags() []string { return slices.Sorted(maps.Keys(localCalls)) }

type rawSourcesKey struct{}

// WithRawSources names the raw sources of the item a call works, for a call
// whose source depends on it (media.describe). With none it says the source is
// known and holds nothing raw.
func WithRawSources(ctx context.Context, s ...RawSource) context.Context {
	return context.WithValue(ctx, rawSourcesKey{}, s)
}

// ErrImageHeld marks an image call refused because the image's source stays on
// this Mac, where no model takes images. It is about that image only: the
// provider works, and images of other sources can go on.
var ErrImageHeld = errors.New("the image's source stays on this Mac, where no model takes images")

type replySchemaKey struct{}

// WithReplySchema gives the reply schema of a call whose reply differs from
// call to call: a reaction command (by the tool it builds) and an automation's
// llm(). Only a local model is held to it. A call whose tag has a fixed schema
// ignores it, so a value left on a context cannot change another call.
func WithReplySchema(ctx context.Context, s *jsonschema.Schema) context.Context {
	return context.WithValue(ctx, replySchemaKey{}, s)
}

// ReplySchemaFrom returns the schema WithReplySchema set, nil when none.
func ReplySchemaFrom(ctx context.Context) *jsonschema.Schema {
	s, _ := ctx.Value(replySchemaKey{}).(*jsonschema.Schema)
	return s
}

type carriedSourcesKey struct{}

// WithCarriedSources adds sources whose raw text the caller may have put into
// the prompt of any call under ctx: an automation's script writes a built-in's
// prompt itself, so the call's row cannot know. It only adds; no value can
// clear a call.
func WithCarriedSources(ctx context.Context, s ...RawSource) context.Context {
	return context.WithValue(ctx, carriedSourcesKey{}, s)
}

// RawSourcesFor returns the raw sources the call on ctx may send: its own and
// the carried ones. An untagged call or an unknown tag may send everything.
// WithRawSources is heard only for the call that depends on its item, so a
// value left on a context can never clear another call.
func RawSourcesFor(ctx context.Context) []RawSource {
	raw := ownRawSources(ctx)
	carried, _ := ctx.Value(carriedSourcesKey{}).([]RawSource)
	for _, s := range carried {
		if !slices.Contains(raw, s) {
			raw = append(slices.Clip(raw), s)
		}
	}
	return raw
}

func ownRawSources(ctx context.Context) []RawSource {
	tag, _ := SourceFromContext(ctx)
	if tag == mediaDescribeSource {
		if s, ok := ctx.Value(rawSourcesKey{}).([]RawSource); ok {
			return s
		}
	}
	c, ok := LocalCallFor(tag)
	if !ok {
		return []RawSource{RawSlack, RawEmail, RawMeetings}
	}
	return c.Raw
}
