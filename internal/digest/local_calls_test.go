package digest

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// pinnedLocalCalls is every row with a raw source, as agreed: a change here
// changes what leaves the Mac.
var pinnedLocalCalls = map[string]LocalCall{
	"digest.channel":                {Raw: []RawSource{RawSlack}, Reply: ReplySchema, Limit: LimitThree},
	"digest.channel_batch":          {Raw: []RawSource{RawSlack}, Reply: ReplySchema, Limit: LimitThree},
	"reactioncmd.command":           {Raw: []RawSource{RawSlack}, Reply: ReplySchema, Limit: LimitThree},
	"tracks.extract_batch":          {Raw: []RawSource{RawSlack}, Reply: ReplySchema, Limit: LimitExisting},
	"people.reduce":                 {Raw: []RawSource{RawSlack}, Reply: ReplySchema, Limit: LimitExisting},
	"memory.extract_episodes":       {Raw: []RawSource{RawSlack}, Reply: ReplySchema, Limit: LimitExisting},
	"memory.extract_episodes_batch": {Raw: []RawSource{RawSlack}, Reply: ReplySchema, Limit: LimitExisting},
	"inbox.style_sample":            {Raw: []RawSource{RawSlack}, Reply: ReplyText, Limit: LimitOnce},
	"inbox.setup":                   {Raw: []RawSource{RawSlack, RawEmail}, Reply: ReplySchema, Limit: LimitOnce},
	"memory.render_channel_digest":  {Raw: []RawSource{RawSlack}, Reply: ReplySchema, Limit: LimitOnce},

	"memory.extract_email_episodes": {Raw: []RawSource{RawEmail}, Reply: ReplySchema, Limit: LimitThree},
	"ideas.digest_email":            {Raw: []RawSource{RawEmail}, Reply: ReplySchema, Limit: LimitThree},

	"meeting.recap":    {Raw: []RawSource{RawMeetings}, Reply: ReplySchema, Reasoning: true, Limit: LimitOnce},
	"meeting.notes":    {Raw: []RawSource{RawMeetings}, Reply: ReplyText, Reasoning: true, Limit: LimitOnce},
	"meeting.chapters": {Raw: []RawSource{RawMeetings}, Reply: ReplySchema, Reasoning: true, Limit: LimitOnce},
	"meeting.followup": {Raw: []RawSource{RawMeetings}, Reply: ReplyText, Reasoning: true, Limit: LimitOnce},

	"meeting.prep":   {Raw: []RawSource{RawSlack, RawEmail}, Reply: ReplySchema, Reasoning: true, Limit: LimitOnce},
	"light":          {Raw: []RawSource{RawSlack, RawEmail}, Reply: ReplySchema, Limit: LimitExisting},
	"media.describe": {Raw: []RawSource{RawSlack, RawEmail}, Reply: ReplySchema, Limit: LimitExisting},

	// The design's table gives these three Slack and mail only; they carry
	// meetings too, because a recipe can hand them transcript text.
	"briefing.daily":        {Raw: []RawSource{RawSlack, RawEmail, RawMeetings}, Reply: ReplySchema, Limit: LimitExisting},
	"customtrack.shortlist": {Raw: []RawSource{RawSlack, RawEmail, RawMeetings}, Reply: ReplySchema, Limit: LimitOnce},
	"customtrack.run":       {Raw: []RawSource{RawSlack, RawEmail, RawMeetings}, Reply: ReplySchema, Limit: LimitExisting},

	"catchup.compose":       {Raw: []RawSource{RawSlack, RawEmail, RawMeetings}, Reply: ReplySchema, Limit: LimitOnce},
	"ideas.consolidate":     {Raw: []RawSource{RawSlack, RawEmail, RawMeetings}, Reply: ReplySchema, Limit: LimitThree},
	"automation.llm":        {Raw: []RawSource{RawSlack, RawEmail, RawMeetings}, Reply: ReplyRecipe, Limit: LimitOnce},
	"automation.llm.strong": {Raw: []RawSource{RawSlack, RawEmail, RawMeetings}, Reply: ReplyRecipe, Limit: LimitOnce},
}

func TestLocalCalls_PinnedRows(t *testing.T) {
	for tag, want := range pinnedLocalCalls {
		if got, ok := LocalCallFor(tag); !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("row %q = %+v (found %v), want %+v", tag, got, ok, want)
		}
	}
	for tag, c := range localCalls {
		if _, pinned := pinnedLocalCalls[tag]; len(c.Raw) > 0 && !pinned {
			t.Errorf("row %q has raw sources %v but is not pinned here", tag, c.Raw)
		}
	}
}

// Every tag a Generate call can carry has a row, and no row outlives its call.
func TestLocalCalls_EveryGenerateTagHasARow(t *testing.T) {
	scan := scanGenerateCalls(t)
	for _, f := range scan.failures {
		t.Error(f) // an untagged call has no tag to look up below
	}
	for tag, loc := range scan.tags {
		if _, ok := localCalls[tag]; !ok {
			t.Errorf("%s calls Generate tagged %q, which has no row in localCalls: read its prompt builder and add one", loc, tag)
		}
	}
	for tag := range localCalls {
		// "ask" does not go through a Generator, so the scan has no site for it.
		if _, ok := scan.tags[tag]; !ok && tag != "ask" {
			t.Errorf("row %q matches no Generate call", tag)
		}
	}
}

func TestLocalCalls_EmptySetHasAReason(t *testing.T) {
	for tag, c := range localCalls {
		if len(c.Raw) == 0 && strings.TrimSpace(c.Why) == "" {
			t.Errorf("row %q says nothing raw is sent but gives no reason", tag)
		}
	}
}

// A row that reads chats or agent sessions says that their older text may hold
// raw content.
func TestLocalCalls_OldTextExceptionIsNamed(t *testing.T) {
	for _, tag := range []string{
		"chat.title", "targets.next_step", "instructions.suggest", "coach.propose",
		"workbench.spec_review", "workbench.ask_guard", "watchman.judge", "watchman.draft",
	} {
		if !strings.Contains(localCalls[tag].Why, "may quote raw content, an exception the design states openly") {
			t.Errorf("row %q does not name the exception: %q", tag, localCalls[tag].Why)
		}
	}
	if why := localCalls["coach.propose"].Why; !strings.Contains(why, "the owner's lines in sessions and chats") {
		t.Errorf("coach.propose does not say the owner's chat lines go in: %q", why)
	}
}

func TestLocalCalls_RawRowHasReplyAndLimit(t *testing.T) {
	replies := []ReplyKind{ReplySchema, ReplyText, ReplyRecipe}
	limits := []LimitKind{LimitExisting, LimitThree, LimitOnce}
	for tag, c := range localCalls {
		if len(c.Raw) == 0 {
			continue
		}
		if !slices.Contains(replies, c.Reply) {
			t.Errorf("row %q has reply kind %q", tag, c.Reply)
		}
		if !slices.Contains(limits, c.Limit) {
			t.Errorf("row %q has limit kind %q", tag, c.Limit)
		}
	}
}

func TestRawSourcesFor_UntaggedSeesEverything(t *testing.T) {
	want := []RawSource{RawSlack, RawEmail, RawMeetings}
	for name, ctx := range map[string]context.Context{
		"untagged":    context.Background(),
		"unknown tag": WithSource(context.Background(), "no.such.call"),
	} {
		if got := RawSourcesFor(ctx); !slices.Equal(got, want) {
			t.Errorf("%s: RawSourcesFor = %v, want %v", name, got, want)
		}
	}
}

func TestRawSourcesFor(t *testing.T) {
	bg := context.Background()
	tests := []struct {
		name string
		ctx  context.Context
		want []RawSource
	}{
		{"raw row", WithSource(bg, "people.reduce"), []RawSource{RawSlack}},
		{"empty row", WithSource(bg, "people.batch"), nil},
		{"image of unknown origin", WithSource(bg, "media.describe"), []RawSource{RawSlack, RawEmail}},
		{"image from mail", WithRawSources(WithSource(bg, "media.describe"), RawEmail), []RawSource{RawEmail}},
		{"image with nothing raw", WithRawSources(WithSource(bg, "media.describe")), nil},
		{"sources set before the tag", WithSource(WithRawSources(bg, RawEmail), "media.describe"), []RawSource{RawEmail}},
		{"another call cannot be cleared", WithRawSources(WithSource(bg, "people.reduce")), []RawSource{RawSlack}},
		{"carried text adds", WithSource(WithCarriedSources(bg, RawSlack, RawEmail), "people.reduce"), []RawSource{RawSlack, RawEmail}},
		{"carried text in an empty row", WithSource(WithCarriedSources(bg, RawEmail), "people.batch"), []RawSource{RawEmail}},
		{"carrying nothing clears nothing", WithSource(WithCarriedSources(bg), "people.reduce"), []RawSource{RawSlack}},
		{"carried text beside an image's source", WithCarriedSources(WithRawSources(WithSource(bg, "media.describe"), RawEmail), RawSlack), []RawSource{RawEmail, RawSlack}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RawSourcesFor(tt.ctx); !slices.Equal(got, tt.want) {
				t.Errorf("RawSourcesFor = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestLocalCallFor_CallerCannotChangeTheTable(t *testing.T) {
	c, _ := LocalCallFor("people.reduce")
	c.Raw[0] = RawMeetings
	if again, _ := LocalCallFor("people.reduce"); again.Raw[0] != RawSlack {
		t.Errorf("the table changed through a returned row: %v", again.Raw)
	}
}
