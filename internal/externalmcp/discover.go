package externalmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"watchtower/internal/claude"
	"watchtower/internal/db"
)

// ServerSpec is what ListTools needs to reach one connection's server: the
// row's transport fields plus its secret's env/headers (an OAuth bearer
// already folded into Headers by the caller).
type ServerSpec struct {
	Kind    string // "stdio" | "http"
	Command string
	Args    []string
	URL     string
	Env     map[string]string
	Headers map[string]string
}

// ListTools connects to the server, runs tools/list (all pages) and returns
// each tool's name and annotations for the QC-02 policy. ctx bounds the whole
// exchange; a stdio server is started for the call in its own process group,
// and the group is stopped before ListTools returns.
func ListTools(ctx context.Context, spec ServerSpec) ([]db.ExternalTool, error) {
	defs, err := ListToolDefs(ctx, spec)
	if err != nil {
		return nil, err
	}
	tools := make([]db.ExternalTool, 0, len(defs))
	for _, d := range defs {
		tools = append(tools, d.Tool)
	}
	return tools, nil
}

// ToolDef is one listed tool as a model is offered it: the QC-02 policy
// fields plus the server's description and input schema (nil when absent).
type ToolDef struct {
	Tool        db.ExternalTool
	Description string
	InputSchema json.RawMessage
}

// ListToolDefs is ListTools with each tool's description and input schema,
// for a caller that offers the tools to a model itself (runtime B). A
// schema that cannot be encoded is left nil.
func ListToolDefs(ctx context.Context, spec ServerSpec) ([]ToolDef, error) {
	transport, stderr, err := serverTransport(ctx, spec)
	if err != nil {
		return nil, err
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "watchtower", Version: "1"}, nil)
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		stopStdioServer(transport) // a server that started but failed the handshake
		return nil, withStderr(fmt.Errorf("connecting to the server: %w", err), stderr)
	}
	// Close stops a stdio server; its error only says how the server went
	// away, which cannot change a listing already taken.
	defer func() { _ = session.Close() }()
	if ct, ok := transport.(*mcp.CommandTransport); ok {
		// Runs before Close (defers are LIFO), while the leader is still
		// alive and its group id cannot have been reused.
		defer KillProcessGroup(ct.Command)
	}

	defs := []ToolDef{}
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			return nil, withStderr(fmt.Errorf("listing tools: %w", err), stderr)
		}
		d := ToolDef{Tool: db.ExternalTool{Name: tool.Name}, Description: tool.Description}
		if tool.Annotations != nil {
			d.Tool.Annotated = true
			d.Tool.ReadOnlyHint = tool.Annotations.ReadOnlyHint
			d.Tool.DestructiveHint = tool.Annotations.DestructiveHint != nil && *tool.Annotations.DestructiveHint
		}
		if tool.InputSchema != nil {
			if b, err := json.Marshal(tool.InputSchema); err == nil {
				d.InputSchema = b
			}
		}
		defs = append(defs, d)
	}
	return defs, nil
}

// stderrHeadLimit bounds how much of a stdio server's stderr a failed
// listing quotes.
const stderrHeadLimit = 2048

// serverTransport is how ListToolDefs and CallTool reach a server:
// discoveryTransport; tests replace it with an in-process fake server.
var serverTransport = discoveryTransport

// discoveryTransport builds the transport for spec, plus (stdio only) the
// buffer collecting the server's stderr for error messages.
func discoveryTransport(ctx context.Context, spec ServerSpec) (mcp.Transport, *headBuffer, error) {
	switch spec.Kind {
	case "stdio":
		t, stderr := stdioTransport(ctx, spec)
		return t, stderr, nil
	case "http":
		endpoint, err := url.Parse(spec.URL)
		if err != nil {
			return nil, nil, fmt.Errorf("parsing the server url: %w", err)
		}
		return &mcp.StreamableClientTransport{
			Endpoint:             spec.URL,
			HTTPClient:           &http.Client{Transport: headerTransport{headers: spec.Headers, origin: endpoint}},
			MaxRetries:           -1,
			DisableStandaloneSSE: true,
		}, nil, nil
	default:
		return nil, nil, fmt.Errorf("unknown connection kind %q", spec.Kind)
	}
}

// stdioTransport builds the command a stdio server runs as, plus the buffer
// collecting its stderr for error messages. ctx ending kills its group.
func stdioTransport(ctx context.Context, spec ServerSpec) (*mcp.CommandTransport, *headBuffer) {
	path := claude.RichPATH() // version-manager and Homebrew dirs first
	cmd := exec.CommandContext(ctx, lookPathIn(spec.Command, path), spec.Args...)
	// The vendor CLI starts stdio servers with its rich PATH and the
	// config's env on top of its own; mirror both, so a server that works
	// in chat also lists. A neutral cwd keeps the server's startup from
	// probing a TCC-protected folder on Watchtower's behalf.
	cmd.Env = append(os.Environ(), "PATH="+path)
	for k, v := range spec.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Dir = os.TempDir()
	// Own process group, so a wrapper's children (npx → node) are
	// stopped with it on cancel and after the listing.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	stderr := &headBuffer{limit: stderrHeadLimit}
	cmd.Stderr = stderr
	return &mcp.CommandTransport{Command: cmd}, stderr
}

// StdioTransport is the transport ListToolDefs and CallTool start a stdio
// server with (rich PATH, the spec's env, a neutral cwd, its own process
// group, killed when ctx ends), for a caller that keeps the session open
// (the agent browser's @playwright/mcp child). The caller may add
// ExtraFiles to t.Command before Connect, and stops the server itself:
// KillProcessGroup(t.Command) while the leader lives, then the session's
// Close. The returned func appends the head of the server's stderr to an
// error.
func StdioTransport(ctx context.Context, spec ServerSpec) (*mcp.CommandTransport, func(error) error) {
	t, stderr := stdioTransport(ctx, spec)
	return t, func(err error) error { return withStderr(err, stderr) }
}

// lookPathIn resolves a bare command name against path the way the vendor
// CLI's spawn would; a name with a slash, or one not found, is returned as
// is (exec then reports the error).
func lookPathIn(name, path string) string {
	if strings.Contains(name, "/") {
		return name
	}
	for _, dir := range filepath.SplitList(path) {
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return name
}

// KillProcessGroup stops a stdio server's whole process group (a wrapper's
// children included) once the listing is done, or (the agent browser) when
// its session stops or its child crashed. Best effort; call it before the
// leader is reaped, while its group id cannot have been reused.
func KillProcessGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

// stopStdioServer stops a stdio transport's process group when Connect
// failed after the server started (a garbled handshake, an early exit):
// no session exists to close it, and a wrapper's children would outlive
// the call. Best effort; a non-stdio transport has nothing to stop.
func stopStdioServer(t mcp.Transport) {
	if ct, ok := t.(*mcp.CommandTransport); ok {
		KillProcessGroup(ct.Command)
	}
}

// headBuffer keeps the first limit bytes written to it (a server's startup
// error comes first) — safe for the transport's concurrent writes.
type headBuffer struct {
	mu    sync.Mutex
	buf   []byte
	limit int
}

func (b *headBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if room := b.limit - len(b.buf); room > 0 {
		b.buf = append(b.buf, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

func (b *headBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(string(b.buf))
}

// withStderr appends the stdio server's stderr, if any, to err.
func withStderr(err error, stderr *headBuffer) error {
	if stderr == nil {
		return err
	}
	if tail := stderr.String(); tail != "" {
		return fmt.Errorf("%w (server stderr: %s)", err, tail)
	}
	return err
}

// headerTransport adds the connection's static/OAuth headers to the
// requests that go to the server's own origin (scheme and host). A redirect
// to another host, or down to http, goes out without them, so a secret never
// leaves for a server the owner did not name.
type headerTransport struct {
	headers map[string]string
	origin  *url.URL
}

func (t headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme == t.origin.Scheme && req.URL.Host == t.origin.Host {
		req = req.Clone(req.Context())
		for k, v := range t.headers {
			req.Header.Set(k, v)
		}
	}
	return http.DefaultTransport.RoundTrip(req)
}
