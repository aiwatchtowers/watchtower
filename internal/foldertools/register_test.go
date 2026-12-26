package foldertools

import (
	"context"
	"slices"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// connect serves f to an in-memory client.
func connect(t *testing.T, f *Folder) *mcpsdk.ClientSession {
	t.Helper()
	s := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "test", Version: "1"}, nil)
	f.Register(s)
	st, ct := mcpsdk.NewInMemoryTransports()
	server, err := s.Connect(context.Background(), st, nil)
	must(t, err)
	client, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "1"}, nil).Connect(context.Background(), ct, nil)
	must(t, err)
	t.Cleanup(func() {
		must(t, client.Close())
		must(t, server.Wait())
	})
	return client
}

func TestRegister(t *testing.T) {
	dir := plainDir(t)
	write(t, dir, "a.txt", "<a & b>\n")
	client := connect(t, openFolder(t, dir))
	listed, err := client.ListTools(context.Background(), nil)
	must(t, err)
	var names []string
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("%s is not annotated read-only", tool.Name)
		}
		if tool.Name == ToolSearch && !strings.Contains(tool.Description, "some matches") {
			t.Errorf("%s does not say what truncated means: %s", tool.Name, tool.Description)
		}
		if tool.Name == ToolSearch && !strings.Contains(tool.Description, "without a mark") {
			t.Errorf("%s does not say that a cut line has no mark: %s", tool.Name, tool.Description)
		}
		if tool.Name == ToolList && !strings.Contains(tool.Description, "UTF-8") {
			t.Errorf("%s does not say which names are left out: %s", tool.Name, tool.Description)
		}
	}
	slices.Sort(names)
	if want := []string{"folder_list", "folder_read", "folder_search"}; !slices.Equal(names, want) {
		t.Errorf("tools = %q, want %q", names, want)
	}

	call := func(name string, args map[string]any) (string, bool) {
		t.Helper()
		r, err := client.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: a protocol error: %v", name, err)
		}
		if len(r.Content) != 1 || r.StructuredContent != nil {
			t.Fatalf("%s: %d contents, structured %v; want one text", name, len(r.Content), r.StructuredContent)
		}
		text, ok := r.Content[0].(*mcpsdk.TextContent)
		if !ok {
			t.Fatalf("%s: content is %T", name, r.Content[0])
		}
		return text.Text, r.IsError
	}
	for _, tc := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{ToolList, nil, `{"files":[{"path":"a.txt","size":8}]}`},
		{ToolSearch, map[string]any{"query": "&"}, `{"matches":[{"path":"a.txt","line":1,"text":"<a & b>","before":[],"after":[]}],"files_searched":1,"truncated":false}`},
		{ToolRead, map[string]any{"path": "a.txt"}, `{"path":"a.txt","from_line":1,"total_lines":1,"text":"1\t<a & b>"}`},
	} {
		if got, failed := call(tc.tool, tc.args); failed || got != tc.want {
			t.Errorf("%s = %s, failed %v; want %s", tc.tool, got, failed, tc.want)
		}
		args := map[string]any{"path": "a.txt", "query": "x", "surprise": 1}
		if tc.tool != ToolRead {
			delete(args, "path")
		}
		if tc.tool != ToolSearch {
			delete(args, "query")
		}
		if got, failed := call(tc.tool, args); !failed || !strings.Contains(got, "surprise") {
			t.Errorf("%s with an unknown argument = %s, failed %v", tc.tool, got, failed)
		}
	}
	if got, failed := call(ToolRead, map[string]any{"path": "../x"}); !failed || got != "outside the folder" {
		t.Errorf("folder_read(../x) = %s, failed %v", got, failed)
	}
}
