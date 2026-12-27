package acpkittest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"syscall"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"watchtower/internal/foldertools"
	"watchtower/internal/fsutil"
)

const (
	// FolderServer is the scenario of a stand-in for `watchtower mcp
	// --read-folder`: the real folder tools, and the lock on the ready file,
	// from the same arguments.
	FolderServer = "a folder server"
	// FolderAgent is the scenario of an agent that uses the MCP server it is
	// given: it reads each file that the prompt names, searches for each quoted
	// word, and answers with the last lines of what it got and those with a
	// marker. Without a file it answers with the words. Its one argument is how
	// the CLI writes a tool's name, of the server's and the tool's ("%s_%s").
	// Without a verb it is the one tool through which the CLI calls every
	// server's, and the call's input then names both, as agy's does.
	FolderAgent = "a folder agent"
	// FolderAgentStalls is FolderAgent that waits for a cancel after its first
	// tool result.
	FolderAgentStalls = "a folder agent that stalls"

	// runsApart is the scenario of a CLI that runs its server, which is its
	// arguments, in a process group of the server's own.
	runsApart = "a server apart"
)

func runFolderServer() {
	fifo := report()
	after := func(flag string) string { return os.Args[slices.Index(os.Args, flag)+1] }
	folder, err := foldertools.Open(after("--read-folder"))
	if err != nil {
		panic(err)
	}
	var lock any // held to the end: the lock goes with its file
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "watchtower"}, &mcpsdk.ServerOptions{
		InitializedHandler: func(ctx context.Context, _ *mcpsdk.InitializedRequest) {
			held, err := fsutil.LockFileSharedNoFollow(ctx, after("--ready-file"))
			if err != nil {
				panic(err)
			}
			lock = held
		},
	})
	folder.Register(server)
	_ = server.Run(context.Background(), &mcpsdk.StdioTransport{}) // until stdin ends
	runtime.KeepAlive(fifo)
	runtime.KeepAlive(&lock)
}

func runApart() {
	cmd := exec.Command(os.Args[1], os.Args[2:]...)
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = noFake(), os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Run(); err != nil {
		panic(err)
	}
}

// noFake is the environment for a child that is no fake.
func noFake() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "ACPKIT_") })
}

// mount starts the server of session/new m, in this process's group.
func (a *fakeAgent) mount(m inbound) {
	server := m.Params.MCPServers[0]
	cmd := exec.Command(server.Command, server.Args...)
	cmd.Env = noFake()
	for _, v := range server.Env {
		cmd.Env = append(cmd.Env, v.Name+"="+v.Value)
	}
	session, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "agent"}, nil).Connect(context.Background(), &mcpsdk.CommandTransport{Command: cmd}, nil)
	if err != nil {
		panic(err)
	}
	if _, err := session.ListTools(context.Background(), nil); err != nil { // the server is up when the turn begins
		panic(err)
	}
	a.tools, a.server = session, server.Name
}

func (a *fakeAgent) playFolder(m inbound) {
	var asked strings.Builder
	for _, block := range m.Params.Prompt {
		asked.WriteString(block.Text)
	}
	files := promptFiles.FindAllString(asked.String(), -1)
	var words, said []string
	for _, w := range promptWords.FindAllStringSubmatch(asked.String(), -1) {
		words = append(words, w[1])
	}
	if len(files) == 0 {
		words, said = nil, words
	}
	for i, value := range append(files, words...) {
		tool, arg := foldertools.ToolRead, "path"
		if i >= len(files) {
			tool, arg = foldertools.ToolSearch, "query"
		}
		id, args := fmt.Sprintf("call-%d", i), map[string]any{arg: value}
		input, _ := json.Marshal(args)
		name := os.Args[1]
		if strings.Contains(name, "%") {
			name = fmt.Sprintf(name, a.server, tool)
		} else {
			input, _ = json.Marshal(map[string]any{"ServerName": a.server, "ToolName": tool, "Arguments": args})
		}
		a.update(m.Params.SessionID, fmt.Sprintf(`{"sessionUpdate":"tool_call","toolCallId":%q,"name":%q,"title":"t","status":"in_progress","rawInput":%s}`, id, name, input))
		result, err := a.tools.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			panic(err)
		}
		text, status := result.Content[0].(*mcpsdk.TextContent).Text, "completed"
		if result.IsError {
			status = "failed"
		}
		shown, _ := json.Marshal(text)
		a.update(m.Params.SessionID, fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":%q,"status":%q,"content":[{"type":"content","content":{"type":"text","text":%s}}]}`, id, status, shown))
		var page struct{ Text string }
		if json.Unmarshal([]byte(text), &page) == nil {
			text = page.Text
		}
		lines := strings.Split(text, "\n")
		for i, line := range lines {
			if i == len(lines)-1 || strings.Contains(line, "marker") {
				said = append(said, value+": "+line)
			}
		}
		if a.scenario == FolderAgentStalls {
			for a.receive().Method != "session/cancel" {
			}
			a.send(`{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"cancelled"}}`, m.ID)
			return
		}
	}
	text, _ := json.Marshal(strings.Join(said, "\n"))
	a.update(m.Params.SessionID, `{"sessionUpdate":"agent_message_chunk","messageId":"m1","content":{"type":"text","text":`+string(text)+`}}`)
	a.send(`{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}`, m.ID)
}
