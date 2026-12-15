package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"watchtower/internal/db"
	"watchtower/internal/workbenchguide"
)

// WorkbenchGuideTool serves one topic of the watchtower-workbench skill's
// guide (spec 2026-12-15-lean-agent-context-design §2).
const WorkbenchGuideTool = "workbench_guide"

type workbenchGuideArgs struct {
	Topic string `json:"topic,omitempty" jsonschema:"the topic to read; omit it to list the topics"`
}

type guideTopicView struct {
	Topic string `json:"topic"`
	Text  string `json:"text"`
}

type guideEntryView struct {
	Topic string `json:"topic"`
	When  string `json:"when"`
}

type guideListView struct {
	Topics []guideEntryView `json:"topics"`
	Note   string           `json:"note"`
}

// NewWorkbenchGuide returns a guide topic's text, or the list of topics when
// the topic is empty or unknown — never an error for a topic name. It reads
// only the embedded texts: no database, disk or network.
func NewWorkbenchGuide() *Tool {
	return &Tool{
		Name: WorkbenchGuideTool,
		Description: "Read one topic of the watchtower-workbench skill's guide: the detail for a particular step, " +
			"which the skill tells you to read before that step. Without a topic, or with an unknown one, it lists " +
			"the topics with when to read each.",
		InputSchema: mustSchema[workbenchGuideArgs](WorkbenchGuideTool),
		Access:      AccessRead,
		Surfaces:    sessionToolSurfaces,
		Execute: func(_ context.Context, _ *db.DB, call Call) (any, error) {
			var a workbenchGuideArgs
			if len(call.Args) > 0 {
				if err := json.Unmarshal(call.Args, &a); err != nil {
					return nil, &ValidationError{Msg: "invalid arguments: " + err.Error()}
				}
			}
			if tp, ok := workbenchguide.Lookup(a.Topic); ok {
				return guideTopicView{Topic: tp.Name, Text: tp.Text}, nil
			}
			list := guideListView{Note: "Pass one of these topics to read it."}
			if a.Topic != "" {
				list.Note = fmt.Sprintf("There is no topic %q. Pass one of these topics to read it.", a.Topic)
			}
			for _, tp := range workbenchguide.Topics() {
				list.Topics = append(list.Topics, guideEntryView{Topic: tp.Name, When: tp.When})
			}
			return list, nil
		},
	}
}
