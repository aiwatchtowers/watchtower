package inboxrules

import (
	"errors"
	"fmt"
	"testing"
)

const (
	userA   = "1:UA"
	userB   = "1:UB"
	chanC   = "1:C1"
	chanDM  = "1:D1"
	mention = "mention"
)

func fold(key string, pos int, set func(*Rule)) Rule {
	r := Rule{Key: key, Action: ActionFold, Position: pos}
	set(&r)
	return r
}

func top(key string, pos int, set func(*Rule)) Rule {
	r := Rule{Key: key, Action: ActionTop, Position: pos}
	set(&r)
	return r
}

func senders(ids ...string) func(*Rule)  { return func(r *Rule) { r.Senders = ids } }
func kinds(ks ...string) func(*Rule)     { return func(r *Rule) { r.Kinds = ks } }
func channels(ids ...string) func(*Rule) { return func(r *Rule) { r.Channels = ids } }
func projects(ps ...string) func(*Rule)  { return func(r *Rule) { r.Projects = ps } }
func both(fs ...func(*Rule)) func(*Rule) {
	return func(r *Rule) {
		for _, f := range fs {
			f(r)
		}
	}
}

func msg(sender, kind string) Message { return Message{Sender: sender, Kind: kind} }

func slackItem(trigger, channel string, msgs ...Message) Item {
	return Item{Trigger: trigger, Channel: channel, Messages: msgs}
}

func ticket(trigger, project string) Item {
	return Item{Trigger: trigger, Channel: project[len("jira:"):], Project: project, Messages: []Message{msg("", KindOf(trigger))}}
}

// TestMatch is spec §1.2 case by case (promise P1).
func TestMatch(t *testing.T) {
	channelAB := slackItem(mention, chanC, msg(userA, mention), msg(userB, mention))
	dm := slackItem("dm", chanDM, msg(userA, "dm"))
	unknownBesideA := slackItem(mention, chanC, msg(userA, mention), Message{})
	threadAB := slackItem(mention, chanC, msg(userB, mention), msg(userA, "thread_reply"))
	jiraDemo := ticket("jira_assigned", "jira:DEMO-12")
	linearDemo := Item{Trigger: "linear_assigned", Channel: "DEMO-12", Project: "linear:DEMO-12", Messages: []Message{msg("", "assigned")}}

	cases := []struct {
		name    string
		rules   []Rule
		item    Item
		want    string
		wantKey string
	}{
		{"no rules", nil, channelAB, "", ""},

		{"sender and kind both match", []Rule{fold("r", 0, both(senders(userA), kinds(mention)))},
			slackItem(mention, chanC, msg(userA, mention)), ActionFold, "r"},
		{"the sender matches, the kind does not", []Rule{fold("r", 0, both(senders(userA), kinds("reaction")))},
			slackItem(mention, chanC, msg(userA, mention)), "", ""},
		{"the kind matches, the sender does not", []Rule{fold("r", 0, both(senders(userB), kinds(mention)))},
			slackItem(mention, chanC, msg(userA, mention)), "", ""},
		{"one of two senders is enough", []Rule{fold("r", 0, senders(userB, userA))},
			slackItem(mention, chanC, msg(userA, mention)), ActionFold, "r"},
		{"the channel must match too", []Rule{fold("r", 0, both(senders(userA), channels("1:C2")))},
			slackItem(mention, chanC, msg(userA, mention)), "", ""},

		{"a Jira project", []Rule{fold("r", 0, projects("jira:DEMO"))}, jiraDemo, ActionFold, "r"},
		{"a Jira project does not match Linear's", []Rule{fold("r", 0, projects("jira:DEMO"))}, linearDemo, "", ""},
		{"a Jira project does not match a longer key", []Rule{fold("r", 0, projects("jira:DEMO"))},
			ticket("jira_assigned", "jira:DEMO2-1"), "", ""},
		{"a project rule does not match a message", []Rule{fold("r", 0, projects("jira:DEMO"))},
			slackItem(mention, chanC, msg(userA, mention)), "", ""},
		{"a ticket by its kind", []Rule{top("r", 0, kinds("assigned"))}, jiraDemo, ActionTop, "r"},
		{"a comment is not an assignment", []Rule{top("r", 0, kinds("assigned"))},
			ticket("jira_comment_mention", "jira:DEMO-12"), "", ""},
		{"a person-only rule never matches a Jira item", []Rule{fold("r", 0, senders(userA, "DEMO-12")), top("t", 1, senders(""))},
			jiraDemo, "", ""},

		{"channel item by A and B: top A", []Rule{top("r", 0, senders(userA))}, channelAB, ActionTop, "r"},
		{"channel item by A and B: fold A", []Rule{fold("r", 0, senders(userA))}, channelAB, "", ""},
		{"channel item by A and B: fold A and B", []Rule{fold("r", 0, senders(userA, userB))}, channelAB, ActionFold, "r"},

		{"dm: fold by kind", []Rule{fold("r", 0, kinds("dm"))}, dm, "", ""},
		{"dm: fold by channel", []Rule{fold("r", 0, channels(chanDM))}, dm, "", ""},
		{"dm: fold by sender", []Rule{fold("r", 0, senders(userA))}, dm, ActionFold, "r"},
		{"dm: fold by another sender", []Rule{fold("r", 0, senders(userB))}, dm, "", ""},
		{"dm: top by kind", []Rule{top("r", 0, kinds("dm"))}, dm, ActionTop, "r"},
		{"a dm that mentions the owner is still a dm", []Rule{fold("r", 0, kinds(mention))},
			slackItem("dm", chanDM, msg(userA, mention)), "", ""},

		{"top beats fold whatever the position", []Rule{fold("f", 1, senders(userA)), top("t", 5, senders(userA))},
			slackItem(mention, chanC, msg(userA, mention)), ActionTop, "t"},
		{"two tops: the lower position's key", []Rule{top("late", 7, senders(userA)), top("early", 2, kinds(mention))},
			slackItem(mention, chanC, msg(userA, mention)), ActionTop, "early"},
		{"two folds: the lower position's key", []Rule{fold("late", 7, senders(userA)), fold("early", 2, kinds(mention))},
			slackItem(mention, chanC, msg(userA, mention)), ActionFold, "early"},
		{"equal positions: the first in the list", []Rule{fold("first", 0, senders(userA)), fold("second", 0, kinds(mention))},
			slackItem(mention, chanC, msg(userA, mention)), ActionFold, "first"},

		{"target_due is never matched", []Rule{top("t", 0, channels(chanC)), fold("f", 1, channels(chanC))},
			slackItem("target_due", chanC, msg(userA, "target_due")), "", ""},
		{"a trigger outside the feed is never matched", []Rule{top("t", 0, channels("briefing"))},
			slackItem("briefing_ready", "briefing", msg("", "")), "", ""},

		{"unknown beside A: fold by sender", []Rule{fold("r", 0, senders(userA))}, unknownBesideA, "", ""},
		{"unknown beside A: fold by kind", []Rule{fold("r", 0, kinds(mention))}, unknownBesideA, "", ""},
		{"unknown beside A: fold by channel", []Rule{fold("r", 0, channels(chanC))}, unknownBesideA, ActionFold, "r"},
		{"unknown beside A: top by sender", []Rule{top("r", 0, senders(userA))}, unknownBesideA, ActionTop, "r"},
		{"only unknown: top by sender", []Rule{top("r", 0, senders(userA))}, slackItem(mention, chanC, Message{}), "", ""},

		{"thread by A and B: top B", []Rule{top("r", 0, senders(userB))}, threadAB, ActionTop, "r"},
		{"thread by A and B: fold A", []Rule{fold("r", 0, senders(userA))}, threadAB, "", ""},
		{"thread by A and B: fold A and B", []Rule{fold("r", 0, senders(userA, userB))}, threadAB, ActionFold, "r"},
		{"thread: fold replies with a mention in it", []Rule{fold("r", 0, kinds("thread_reply"))}, threadAB, "", ""},

		{"mail by its kind", []Rule{fold("r", 0, kinds("email"))},
			Item{Trigger: "email_received", Channel: "gmail:5:thr", Messages: []Message{msg("lead@example.com", "email")}}, ActionFold, "r"},
		{"mail by its channel", []Rule{fold("r", 0, channels("imap:2:7:INBOX"))},
			Item{Trigger: "email_received", Channel: "imap:2:7:INBOX", Messages: []Message{msg("lead@example.com", "email")}}, ActionFold, "r"},

		{"a rule with no list matches nothing", []Rule{{Key: "r", Action: ActionFold}, {Key: "t", Action: ActionTop}}, channelAB, "", ""},
		{"an unknown action matches nothing", []Rule{{Key: "r", Action: "hide", Channels: []string{chanC}}}, channelAB, "", ""},
		{"an item with no message is not matched", []Rule{fold("f", 0, channels(chanC)), top("t", 1, channels(chanC))},
			slackItem(mention, chanC), "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			action, key := Match(c.rules, c.item)
			if action != c.want || key != c.wantKey {
				t.Fatalf("Match = (%q, %q), want (%q, %q)", action, key, c.want, c.wantKey)
			}
		})
	}
}

// TestMatch_EmailCaseAndSecondAccount: a mail address matches in any letter
// case. A Slack id is compared exactly, so the same person in a second Slack
// account is another sender and their messages stay visible.
func TestMatch_EmailCaseAndSecondAccount(t *testing.T) {
	rules := []Rule{fold("r", 0, senders("Lead@Example.com", userA))}
	mail := func(from string) Item {
		return Item{Trigger: "email_received", Channel: "gmail:5:thr", Messages: []Message{msg(from, "email")}}
	}
	for _, from := range []string{"Lead@Example.com", "lead@example.com", "LEAD@EXAMPLE.COM"} {
		if action, _ := Match(rules, mail(from)); action != ActionFold {
			t.Errorf("mail from %q: action %q, want fold", from, action)
		}
	}
	if action, _ := Match(rules, mail("lead@example.org")); action != "" {
		t.Errorf("another address: action %q, want none", action)
	}
	if action, _ := Match(rules, slackItem(mention, chanC, msg(userA, mention))); action != ActionFold {
		t.Errorf("the named Slack account: action %q, want fold", action)
	}
	for _, other := range []string{"2:UA", "1:ua", "1:UA2"} {
		if action, _ := Match(rules, slackItem(mention, "2:C1", msg(other, mention))); action != "" {
			t.Errorf("sender %q: action %q, want none", other, action)
		}
	}
	// Both accounts in one channel item: the other account's message keeps
	// it visible.
	if action, _ := Match(rules, slackItem(mention, chanC, msg(userA, mention), msg("2:UA", mention))); action != "" {
		t.Errorf("two accounts in one item: action %q, want none", action)
	}
}

func TestValidate(t *testing.T) {
	many := func(n int) []Rule {
		rules := make([]Rule, n)
		for i := range rules {
			rules[i] = fold(fmt.Sprintf("r%d", i), i, senders(userA))
		}
		return rules
	}
	if err := Validate(nil); err != nil {
		t.Errorf("no rules: %v", err)
	}
	if err := Validate(many(MaxRules)); err != nil {
		t.Errorf("%d rules: %v", MaxRules, err)
	}
	if err := Validate(many(MaxRules + 1)); !errors.Is(err, ErrTooManyRules) {
		t.Errorf("%d rules: %v, want ErrTooManyRules", MaxRules+1, err)
	}
	if err := Validate([]Rule{fold("ok", 0, kinds("dm")), {Key: "empty", Action: ActionFold, Senders: []string{}, Kinds: nil}}); !errors.Is(err, ErrEmptyRule) {
		t.Errorf("four empty arrays: %v, want ErrEmptyRule", err)
	}
	for name, set := range map[string]func(*Rule){
		"senders": senders(userA), "channels": channels(chanC), "projects": projects("jira:DEMO"), "kinds": kinds("dm"),
	} {
		if err := Validate([]Rule{top("r", 0, set)}); err != nil {
			t.Errorf("only %s: %v", name, err)
		}
	}
}

// TestKindOf: the kinds of spec §1.1; a trigger outside the Inbox feed has
// none.
func TestKindOf(t *testing.T) {
	want := map[string]string{
		"mention": "mention", "dm": "dm", "thread_reply": "thread_reply", "reaction": "reaction",
		"jira_assigned": "assigned", "linear_assigned": "assigned",
		"jira_comment_mention": "comment", "linear_comment_mention": "comment",
		"email_received": "email",
		"target_due":     "", "briefing_ready": "", "": "",
	}
	for trigger, kind := range want {
		if got := KindOf(trigger); got != kind {
			t.Errorf("KindOf(%q) = %q, want %q", trigger, got, kind)
		}
	}
	if len(Triggers()) != 9 {
		t.Errorf("Triggers() = %v, want the 9 feed triggers", Triggers())
	}
}

// TestMatch_DirectMentionNeedsItsSender: a direct message that also @mentions
// the owner carries the kind "mention". It is still a direct message, so only
// a fold rule that names its sender folds it.
func TestMatch_DirectMentionNeedsItsSender(t *testing.T) {
	item := Item{Trigger: mention, Channel: chanDM, Direct: true, Messages: []Message{msg(userA, mention)}}
	for name, rule := range map[string]Rule{
		"by kind":    {Key: "r", Action: ActionFold, Kinds: []string{mention}},
		"by channel": {Key: "r", Action: ActionFold, Channels: []string{chanDM}},
	} {
		if action, _ := Match([]Rule{rule}, item); action != "" {
			t.Errorf("%s: action = %q, want none", name, action)
		}
	}
	if action, _ := Match([]Rule{{Key: "r", Action: ActionFold, Senders: []string{userA}}}, item); action != ActionFold {
		t.Errorf("by sender: action = %q, want fold", action)
	}
	if action, _ := Match([]Rule{{Key: "r", Action: ActionTop, Kinds: []string{mention}}}, item); action != ActionTop {
		t.Errorf("top by kind: action = %q, want top", action)
	}
}
