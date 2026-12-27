package foldertools

import (
	"context"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The tools' names.
const (
	ToolList   = "folder_list"
	ToolSearch = "folder_search"
	ToolRead   = "folder_read"
)

// Register adds the three tools to s.
func (f *Folder) Register(s *mcpsdk.Server) {
	addTool(s, ToolList, "List the folder's files, sorted by path, at most 500 a page. "+
		"When next_after is there, more files follow: pass it as after. "+
		"Files that git ignores, hidden folders, binaries and credentials are not listed, "+
		"nor are files whose names are not valid UTF-8.", f.list)
	addTool(s, ToolSearch, "Search the text of the folder's files, line by line. "+
		"Matches are sorted by path and line. A line over 400 characters is cut to 400 without a mark: "+
		"around the match, or from the start of a context line. "+
		"When truncated is true, these are some matches, not the first ones and not all: "+
		"narrow the search with under, match or a longer query. "+
		"It is also true when a file changed during the search, and when one match with its context is too long: "+
		"then the context lines farthest from it are left out.", f.search)
	addTool(s, ToolRead, "Read a text file of the folder. Each line of text is its number, a tab and the line; "+
		"a line over 2000 characters is cut and marked. "+
		"When next_line is there, more lines follow: pass it as from_line.", f.read)
}

// addTool adds one read-only tool. Its result is the JSON text alone, whose
// size is bounded; the SDK turns a returned error into an error result.
func addTool[A, R any](s *mcpsdk.Server, name, description string, call func(context.Context, A) (R, error)) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        name,
		Description: description,
		Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, args A) (*mcpsdk.CallToolResult, any, error) {
		r, err := call(ctx, args)
		if err != nil {
			return nil, nil, err
		}
		text, err := encode(r)
		if err != nil {
			return nil, nil, err
		}
		return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: text}}}, nil, nil
	})
}
