package digest

import (
	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/replyschema"
)

// runningSummary is the shape the digest prompts ask for. The pipeline stores
// it as written and shows it to the next run, so no parser declares it.
type runningSummary struct {
	ActiveTopics []struct {
		Topic           string   `json:"topic"`
		Status          string   `json:"status"`
		Started         string   `json:"started"`
		LastUpdate      string   `json:"last_update"`
		KeyParticipants []string `json:"key_participants"`
		Summary         string   `json:"summary"`
	} `json:"active_topics"`
	RecentDecisions []struct {
		Decision string `json:"decision"`
		Date     string `json:"date"`
		By       string `json:"by"`
		Status   string `json:"status"`
	} `json:"recent_decisions"`
	ChannelDynamics string   `json:"channel_dynamics"`
	OpenQuestions   []string `json:"open_questions"`
}

// ReplySchemas returns the reply schema of each of the package's calls a local
// model may run, by call tag.
func ReplySchemas() map[string]*jsonschema.Schema {
	batch := replyschema.For[BatchChannelResult]()
	describeChannelDigest(batch)
	channel := replyschema.For[DigestResult]()
	describeChannelDigest(channel)
	return map[string]*jsonschema.Schema{
		"digest.channel":       channel,
		"digest.channel_batch": replyschema.List(batch),
	}
}

// describeChannelDigest settles the part the two results share.
func describeChannelDigest(s *jsonschema.Schema) {
	running := replyschema.For[runningSummary]()
	replyschema.Enum(running, "active_topics.status", "in_progress", "resolved", "stale")
	replyschema.Set(s, "running_summary", running)
	replyschema.Require(s, "running_summary")

	// Only a cross-channel digest names a decision's channel.
	replyschema.Drop(s, "topics.decisions.channel_id")
	replyschema.Enum(s, "topics.decisions.importance", "high", "medium", "low")
	replyschema.Enum(s, "topics.action_items.status", "open")
	replyschema.Enum(s, "topics.situations.type", "bottleneck", "conflict", "collaboration", "knowledge_transfer",
		"decision_deadlock", "mentoring", "escalation", "handoff", "misalignment")
	replyschema.Enum(s, "topics.situations.participants.role", "blocker", "affected", "initiator", "resolver",
		"mediator", "mentor", "mentee", "decision_maker", "contributor")
}
