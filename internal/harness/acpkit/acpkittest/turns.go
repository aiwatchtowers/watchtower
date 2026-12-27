package acpkittest

const (
	hello   = `{"sessionUpdate":"agent_message_chunk","messageId":"m1","content":{"type":"text","text":"Hello"}}`
	endTurn = `answer {"stopReason":"end_turn","_meta":{}}`

	// The tool call of "permission", as OpenCode 2 sends it (capture L0-9).
	shellInput = `"kind":"execute","title":"touch probe.txt","locations":[{"path":"/work"}],"rawInput":{"command":"touch probe.txt","workdir":"/work"}`
	shellDone  = `{"sessionUpdate":"tool_call_update","toolCallId":"call-1",` + shellInput

	// OpenCode tells the usage twice: the split in the answer to the prompt,
	// context and cost in an update before it (capture L0-1).
	usageUpdate = `{"sessionUpdate":"usage_update","used":5883,"size":1048576,"cost":{"amount":0,"currency":"USD"}}`
	usageSplit  = `"usage":{"inputTokens":355,"outputTokens":10,"totalTokens":5883,"thoughtTokens":26,"cachedReadTokens":5492}`
)

// turns are the steps (see play) of the scenarios that bring their own turn.
var turns = map[string][]string{
	"text": {
		hello,
		`{"sessionUpdate":"agent_message_chunk","messageId":"m1","content":{"type":"text","text":" world"}}`,
		endTurn,
	},
	"tools": {
		`{"sessionUpdate":"tool_call","toolCallId":"call-1","name":"read","title":"read","kind":"read","status":"pending","rawInput":{}}`,
		`{"sessionUpdate":"tool_call_update","toolCallId":"call-1","status":"in_progress","rawInput":{"path":"/work/a.txt"}}`,
		`{"sessionUpdate":"tool_call_update","toolCallId":"call-1","status":"completed","content":[{"type":"content","content":{"type":"text","text":"file text"}}]}`,
		hello,
		endTurn,
	},
	"permission": {
		`{"sessionUpdate":"tool_call","toolCallId":"call-1","name":"shell","title":"shell","kind":"execute","status":"pending","locations":[{"path":"/work"}],"rawInput":{"cwd":"/work"}}`,
		`{"sessionUpdate":"tool_call_update","toolCallId":"call-1","status":"in_progress",` + shellInput + `}`,
		`ask {"toolCallId":"call-1","name":"shell","status":"pending",` + shellInput + `}`,
	},
	"usage":      {hello, usageUpdate, `answer {"stopReason":"end_turn",` + usageSplit + `,"_meta":{}}`},
	"crash":      {hello, "exit 3"},
	"hang":       {hello, "outlive"}, // deaf to a cancel, to signals and to the end of stdin
	"badjson":    {hello, `raw {"jsonrpc":"2.0",`},
	"grandchild": {hello, endTurn}, // has a child in its group from the start
}

// What "permission" goes on with.
var (
	permitted = []string{
		shellDone + `,"status":"completed","content":[{"type":"content","content":{"type":"text","text":"done"}}]}`,
		endTurn,
	}
	declined = []string{
		shellDone + `,"status":"failed","content":[{"type":"content","content":{"type":"text","text":"The user declined this tool call"}}],"rawOutput":{"metadata":{},"error":"The user declined this tool call"}}`,
		`answer {"stopReason":"cancelled","usage":{"inputTokens":3771,"outputTokens":46,"totalTokens":4858,"thoughtTokens":17,"cachedReadTokens":1024},"_meta":{}}`,
	}
)
