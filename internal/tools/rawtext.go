package tools

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"watchtower/internal/config"
	"watchtower/internal/db"
)

// The owner can keep a source on this Mac (Settings → AI → On This Mac Only,
// config ai.local_only): its raw text then goes only to a model on this Mac.
// Every chat and agent that calls a tool runs a cloud model unless its binding
// says otherwise (Binding.LocalModel), so the registry refuses or cleans raw
// text for it. What Watchtower's own AI wrote about a source stays readable.

// RawMark says what a tool does with the raw text of a source kept on this Mac.
type RawMark int

const (
	// RawUndecided is no decision: READ-01's guard fails a CompanyData tool
	// left with it.
	RawUndecided RawMark = iota
	// RawRefuse marks a tool whose answer is the raw text itself: the registry
	// refuses the call while one of its RawSources is hidden.
	RawRefuse
	// RawFilter marks a tool that answers without the raw text of its hidden
	// RawSources; its Execute asks Call.Hides.
	RawFilter
	// RawProcessed marks a tool that returns no raw text of these sources;
	// processedReadTools has the reason.
	RawProcessed
)

// ErrKeptOnThisMac is behind the ValidationError of a read refused because the
// source is kept on this Mac.
var ErrKeptOnThisMac = errors.New("source kept on this Mac")

// localSources are the sources that can be kept on this Mac, in display order,
// under the names the settings screen gives them.
var localSources = []struct{ id, name string }{
	{config.LocalOnlySlack, "Slack"},
	{config.LocalOnlyEmail, "Email"},
	{config.LocalOnlyMeetings, "Meetings"},
}

// AllLocalSources returns every source that can be kept on this Mac: what a
// process hides when it cannot read the setting.
func AllLocalSources() []string {
	out := make([]string, 0, len(localSources))
	for _, s := range localSources {
		out = append(out, s.id)
	}
	return out
}

// RawSourcesOf are the sources whose raw text t can return for args: RawSources,
// or fewer when the arguments prove it. Arguments that do not parse prove
// nothing.
func (t *Tool) RawSourcesOf(args json.RawMessage) []string {
	if t.rawSourcesIn != nil {
		return t.rawSourcesIn(args)
	}
	return t.RawSources
}

// KeptText is ErrKeptOnThisMac with the sources that are kept: a caller that
// knows more about the refused call words its own refusal from them.
type KeptText struct{ Sources []string }

func (e *KeptText) Error() string { return ErrKeptOnThisMac.Error() }

// Is matches ErrKeptOnThisMac.
func (e *KeptText) Is(target error) bool { return target == ErrKeptOnThisMac }

// localNames are the settings screen's names of sources, joined, and how many
// there are.
func localNames(sources []string) (string, int) {
	var names []string
	for _, s := range localSources {
		if slices.Contains(sources, s.id) {
			names = append(names, s.name)
		}
	}
	return andList(names), len(names)
}

func andList(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	last := len(names) - 1
	return strings.Join(names[:last], ", ") + " and " + names[last]
}

// KeptOnThisMac is the text a model reads in place of the raw text of sources.
func KeptOnThisMac(sources ...string) string {
	switch names, n := localNames(sources); n {
	case 0:
		return "This source is kept on this Mac, so its raw content isn't available here. Summaries are."
	case 1:
		return names + " is kept on this Mac, so its raw content isn't available here. Summaries are."
	default:
		return names + " are kept on this Mac, so their raw content isn't available here. Summaries are."
	}
}

// KeptAfterRead is the refusal of an automation's call to a cloud model after
// the steps named by read raw text of sources in the same run, and what the
// owner can do about it.
func KeptAfterRead(sources, by []string) string {
	names, n := localNames(sources)
	is, it := "is", "it"
	if n > 1 {
		is, it = "are", "them"
	}
	return names + " " + is + " kept on this Mac, and this run may have read " + it + " with " + andList(by) +
		", so it can no longer use a cloud model. Use llm(), which runs on this Mac, or untick " + names +
		" in Settings → AI → On This Mac Only."
}

// getTranscriptHint follows get_transcript's refusal.
const getTranscriptHint = " Read the meeting's recap with list_transcripts, or with search_knowledge (sources: recap)."

// keptOnThisMacError refuses a read with KeptOnThisMac's text.
func keptOnThisMacError(sources ...string) error {
	return &ValidationError{Msg: KeptOnThisMac(sources...), Err: ErrKeptOnThisMac}
}

// RefuseKept is the refusal of text that may be raw text of sources while any
// of them is hidden; nil when none is.
func RefuseKept(sources, hidden []string) error {
	return refuseKept(sources, hidden, "")
}

func refuseKept(sources, hidden []string, hint string) error {
	var kept []string
	for _, s := range sources {
		if slices.Contains(hidden, s) {
			kept = append(kept, s)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return &ValidationError{Msg: KeptOnThisMac(kept...) + hint, Err: &KeptText{Sources: kept}}
}

// SetHiddenSources sets where the registry learns which sources are kept on
// this Mac. fn runs once per read call, so a source ticked while a session or a
// server is open is hidden from its next call. Without it nothing is hidden.
func (r *Registry) SetHiddenSources(fn func() []string) { r.hiddenSources = fn }

// SetRecipeSources sets where the registry learns which sources' raw text the
// script of an automation may read: the instruction it gave its track can hold
// that text. Without it such an instruction may hold any.
func (r *Registry) SetRecipeSources(fn func(automationID int64) []string) { r.recipeSources = fn }

// HiddenFor returns the sources whose raw text a call bound to b may not read.
func (r *Registry) HiddenFor(b Binding) []string {
	if b.LocalModel || r.hiddenSources == nil {
		return nil
	}
	return r.hiddenSources()
}

// HiddenText stands in for raw text left out of a row that is still shown.
const HiddenText = "hidden"

// HideActionText drops the text of a proposed action and reports whether there
// was any: a connector call's stored result is the messages it read, and an
// automation's or an Inbox card's arguments can quote one. Nothing says which
// source, so a caller applies it while any is hidden. The proposals of agent
// sessions stay readable: the agent wrote them itself.
func HideActionText(a *db.AgentAction) bool {
	if a.Surface == WorkbenchSurface || a.Surface == TargetsSurface {
		return false
	}
	hid := false
	for _, f := range []struct {
		text *string
		with string
	}{
		{&a.ArgsJSON, `"` + HiddenText + `"`}, {&a.ResultJSON, `"` + HiddenText + `"`},
		{&a.Reason, HiddenText}, {&a.Error, HiddenText},
	} {
		if *f.text != "" {
			*f.text, hid = f.with, true
		}
	}
	return hid
}

// executeRead runs a read tool's Execute with the hidden sources of this
// call, and refuses a RawRefuse tool while one of its sources is among them.
// Binding.OnRawRead gets the sources left, from the same look at the setting.
func (r *Registry) executeRead(ctx context.Context, t *Tool, args json.RawMessage, b Binding) (any, error) {
	hidden := r.HiddenFor(b)
	if t.RawText == RawRefuse {
		if err := refuseKept(t.RawSources, hidden, t.RawHint); err != nil {
			return nil, err
		}
	}
	if b.OnRawRead != nil {
		var given []string
		for _, s := range t.RawSourcesOf(args) {
			if !slices.Contains(hidden, s) {
				given = append(given, s)
			}
		}
		if len(given) > 0 {
			if err := b.OnRawRead(given); err != nil {
				return nil, err
			}
		}
	}
	return t.Execute(ctx, r.db, Call{Args: args, Binding: b, hidden: hidden, recipeSources: r.recipeSources})
}

// Hides reports whether this call may not read source's raw text.
func (c Call) Hides(source string) bool { return slices.Contains(c.hidden, source) }

// HiddenSources lists every source this call may not read raw; empty for a
// local model and when nothing is kept on this Mac.
func (c Call) HiddenSources() []string { return c.hidden }

// HideRaw replaces a non-empty text that came from source with the notice when
// this call may not read it. source "" is an unknown origin: hidden while
// anything is.
func (c Call) HideRaw(text *string, source string) {
	if *text == "" {
		return
	}
	switch {
	case source == "" && len(c.hidden) > 0:
		*text = KeptOnThisMac(c.hidden...)
	case c.Hides(source):
		*text = KeptOnThisMac(source)
	}
}

// inboxTriggerSource is the local source an inbox item's snippet quotes, by
// its trigger type; ok is false for the triggers whose snippet comes from
// Jira, Linear, the calendar or Watchtower itself. A type not listed is an
// unknown origin ("").
func inboxTriggerSource(trigger string) (local string, ok bool) {
	switch trigger {
	case "mention", "dm", "thread_reply", "reaction":
		return config.LocalOnlySlack, true
	case "email_received", "email_cc":
		return config.LocalOnlyEmail, true
	case "decision_made", "briefing_ready", "target_due":
		return "", false
	}
	for _, prefix := range []string{"jira_", "linear_", "calendar_"} {
		if strings.HasPrefix(trigger, prefix) {
			return "", false
		}
	}
	return "", true
}

// InboxSnippetKept reports whether the snippet of an inbox item with this
// trigger quotes one of the kept sources (none = nothing is kept).
func InboxSnippetKept(trigger string, kept []string) bool {
	source, raw := inboxTriggerSource(trigger)
	return raw && len(kept) > 0 && (source == "" || slices.Contains(kept, source))
}

// trackRefKeys are the fields of a track's source ref that point at a message
// or a digest without quoting it.
var trackRefKeys = []string{"ts", "thread_ts", "channel_id", "author", "digest_id", "topic_id"}

// hideMeetingSnippets drops the transcript quotes of a task dossier's meetings.
func hideMeetingSnippets(call Call, meetings []taskMeeting) {
	for i := range meetings {
		call.HideRaw(&meetings[i].Snippet, config.LocalOnlyMeetings)
	}
}

// hideTrack drops a track's raw text from a call that may not read it. Its
// quotes are Slack messages: tracks are extracted from Slack alone
// (tracks.extract_batch) and a ref without a Slack ts is dropped there.
func hideTrack(call Call, t *db.Track) {
	if call.Hides(config.LocalOnlySlack) {
		t.SourceRefs = hideTrackQuotes(t.SourceRefs)
	}
	if len(call.hidden) > 0 {
		HideWatchInstruction(t, call.recipeSources, call.hidden)
	}
}

// HideWatchInstruction replaces the instruction of a track with KeptOnThisMac's
// text when the watch recipe behind it may read a hidden source, and returns
// those sources: its script words the instruction, so it can quote what it read.
// A track of no recipe counts as reading every source: only a custom track has an
// instruction, and that of a deleted recipe stays on its track with nothing left
// to tell what the recipe read.
func HideWatchInstruction(t *db.Track, recipeSources func(automationID int64) []string, hidden []string) []string {
	if t.Instruction == "" {
		return nil
	}
	sources := AllLocalSources()
	if t.AutomationID != 0 && recipeSources != nil {
		sources = recipeSources(t.AutomationID)
	}
	var kept []string
	for _, s := range hidden {
		if slices.Contains(sources, s) {
			kept = append(kept, s)
		}
	}
	if len(kept) > 0 {
		t.Instruction = KeptOnThisMac(kept...)
	}
	return kept
}

// hideTrackQuotes drops the quoted text from a track's source refs, keeping
// what they point at. Refs of any other shape are dropped whole.
func hideTrackQuotes(refs string) string {
	if refs == "" {
		return refs
	}
	var in []map[string]json.RawMessage
	if json.Unmarshal([]byte(refs), &in) != nil {
		return "[]"
	}
	out := make([]map[string]json.RawMessage, 0, len(in))
	for _, fields := range in {
		kept := map[string]json.RawMessage{}
		for _, k := range trackRefKeys {
			if v, ok := fields[k]; ok {
				kept[k] = v
			}
		}
		out = append(out, kept)
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "[]"
	}
	return string(b)
}
