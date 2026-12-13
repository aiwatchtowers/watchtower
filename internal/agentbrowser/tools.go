package agentbrowser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The curated tool layer: a small tool set whose results are shaped for a
// model (outlines, Markdown, filtered snapshots, files for anything big)
// over the child's own tools. Grant, allowlist and audit are the caller's:
// it checks them around each Tool.Handle. See "Tools (the curated set)" in
// docs/superpowers/specs/2026-12-12-agent-browser-design.md.

// toolSchemaBudget is the token budget (chars/4) of the whole serialized
// tool list the browser server offers: these tools plus browser_open,
// browser_login and browser_close.
const toolSchemaBudget = 3000

const (
	// defaultMaxChars is browser_read's max_chars when not given.
	defaultMaxChars = 40000
	// defaultNetworkMax is browser_network's max when not given; maxNetworkMax caps it.
	defaultNetworkMax = 20
	maxNetworkMax     = 100
	// maxBodyBytes cuts each response body browser_network returns.
	maxBodyBytes = 64 << 10
)

// caller is what the layer drives: a Session.
type caller interface {
	Call(ctx context.Context, tool string, args map[string]any) (*mcp.CallToolResult, error)
}

var _ caller = (*Session)(nil)

// Layer is one session's tool state: the last outline (for an action's
// delta), the last snapshot (for browser_changes) and the page URL.
// Handlers run one at a time.
type Layer struct {
	c       caller
	dir     string // the session's output dir
	logger  *log.Logger
	nonce   func() string
	maxFile int64 // the most of a child's file read whole
	// holdScratch tells the session which scratch file a read is in
	// flight on ("" once removed), so its stop sweep spares it.
	holdScratch func(name string)
	// verified tells the session the current tab's URL once the grant
	// check passed on it: the page a crash recovery returns to (never one
	// a result's text named).
	verified func(url string)
	// allowed is the grant's URL check (urlAllowed over its domains); nil
	// checks nothing (the layer on its own, in tests). See enforceGrant.
	allowed func(raw string) bool

	mu       sync.Mutex // held for a whole handler
	url      string
	tabURLs  []string
	current  int  // the current tab's index in tabURLs, -1 when unknown
	touched  bool // the running handler reached the child since the last probe
	probed   bool // the running handler read the tab list
	outline  *outline
	snapshot string
	haveSnap bool
	written  []string // the result files the running handler wrote
}

// dialogTool is the curated tool that answers a page's dialog.
const dialogTool = "browser_dialog"

// cache is what a handler leaves for later calls: the outline an action's
// delta starts from and browser_changes' baseline.
type cache struct {
	outline  *outline
	snapshot string
	haveSnap bool
}

// discard undoes a refused call: its result files go and the cache is
// what it was before the call, so nothing read off a page outside the
// grant outlives the refusal.
func (l *Layer) discard(before cache) {
	for _, name := range l.written {
		if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			l.logf("removing a refused call's result file: %v", withoutPath(err))
		}
	}
	l.written = nil
	l.outline, l.snapshot, l.haveSnap = before.outline, before.snapshot, before.haveSnap
}

// unknownPlace forgets where the browser is (fail closed).
func (l *Layer) unknownPlace() { l.url, l.tabURLs, l.current = "", nil, -1 }

// checkedBefore reports whether a tool's tabs are checked against the
// grant before it runs: every tool but browser_navigate (refused before
// the child when its URL is off the grant, and it leaves the page it is
// on) and browser_dialog (the open dialog blocks the page until handled).
func checkedBefore(name string) bool {
	return name != NavigateTool && name != dialogTool
}

// NewLayer is the tool layer over s; its files go to s's output dir.
// Make exactly one per Session: its scratch sweep takes every scratch
// file in that dir, a second layer's in-flight file included.
func NewLayer(s *Session) *Layer {
	l := newLayer(s, s.opts.OutputDir, s.opts.Logger)
	l.holdScratch = s.holdScratch
	l.verified = s.setLastURL
	return l
}

func newLayer(c caller, dir string, logger *log.Logger) *Layer {
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	return &Layer{c: c, dir: dir, logger: logger, nonce: newNonce, maxFile: maxChildFile, holdScratch: func(string) {}, verified: func(string) {}, current: -1}
}

// PageURL is the current tab's URL, as the browser itself reports it
// (the child's tab list, page.url()) after the latest tool that reached
// the child. "" means unknown: before the first such tool, or when the
// list was refused, did not name exactly one current tab, or its line was
// ambiguous or not an absolute URL, or the session failed or a handler
// panicked. The caller checks it against the grant after every tool and
// treats "" as off the grant (fail closed).
func (l *Layer) PageURL() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.url
}

// TabURLs are every open tab's URL from the same list, in tab order, ""
// for a tab whose URL is unknown; nil when the list is unknown. Popups and
// new tabs show here: the caller checks each against the grant too, ""
// as off the grant.
func (l *Layer) TabURLs() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.tabURLs)
}

func (l *Layer) logf(format string, args ...any) {
	l.logger.Printf("agentbrowser: "+format, args...)
}

// Tool is one curated tool: its definition and its handler. A Go error is
// the session failing (ErrRestarted, ErrClosed, a dead child); a refusal
// the model can act on is a result with IsError.
type Tool struct {
	Def    *mcp.Tool
	Handle func(ctx context.Context, l *Layer, args map[string]any) (*mcp.CallToolResult, error)
}

// handler is a tool body; method expressions like (*Layer).read fit it.
type handler func(l *Layer, ctx context.Context, args map[string]any) (*mcp.CallToolResult, error)

type props = map[string]any

func newTool(name, desc string, properties props, required []string, h handler) Tool {
	schema := map[string]any{"type": "object", "properties": properties}
	if len(required) > 0 {
		schema["required"] = required
	}
	return Tool{
		Def: &mcp.Tool{Name: name, Description: desc, InputSchema: schema},
		Handle: func(ctx context.Context, l *Layer, args map[string]any) (*mcp.CallToolResult, error) {
			l.mu.Lock()
			defer l.mu.Unlock()
			defer func() {
				if p := recover(); p != nil {
					l.unknownPlace() // the browser's place is unknown
					panic(p)
				}
			}()
			l.touched, l.probed, l.written = false, false, nil
			if l.allowed != nil && checkedBefore(name) {
				// A tab may have left the grant since the last call (a
				// timer, a late redirect, a popup): it is blanked and the
				// call refused before its action reaches that page.
				if err := l.probeURL(ctx); err != nil {
					l.unknownPlace()
					return nil, err
				}
				off, err := l.enforceGrant(ctx)
				if err != nil {
					l.unknownPlace()
					return nil, err
				}
				if off != nil {
					return off, nil
				}
				l.touched, l.probed = false, false
			}
			before := cache{l.outline, l.snapshot, l.haveSnap}
			res, err := h(l, ctx, args)
			var cr *childRefusal
			var pf *pageFault
			refused := errors.As(err, &cr) || errors.As(err, &pf)
			if err != nil && !refused {
				l.discard(before)
				l.unknownPlace() // the session failed: the browser's place is unknown
				return nil, err
			}
			if l.touched {
				if err := l.probeURL(ctx); err != nil {
					l.discard(before)
					return nil, err
				}
			}
			if l.probed {
				// Every tab against the grant, after every tool that
				// reached the child: its result wins over the tool's, and
				// what the call read is dropped with it.
				off, err := l.enforceGrant(ctx)
				if err != nil {
					l.discard(before)
					l.unknownPlace()
					return nil, err
				}
				if off != nil {
					l.discard(before)
					return off, nil
				}
			}
			if refused || (res != nil && res.IsError) {
				// A refusal (a dialog cut the call short, a page error, a
				// stale ref the handler turned into an error result)
				// leaves nothing either: no file, no baseline.
				l.discard(before)
			}
			switch {
			case cr != nil && cr.dialog:
				return l.dialogError(cr.text)
			case cr != nil:
				return l.pageError(cr.text)
			case pf != nil:
				return toolError(pf.msg), nil
			}
			return res, nil
		},
	}
}

var (
	str     = props{"type": "string"}
	integer = props{"type": "integer"}
	boolean = props{"type": "boolean"}
	target  = props{"type": "string", "description": "a ref from find/snapshot (e12) or a unique CSS selector"}
	strList = props{"type": "array", "items": str}
)

// passthroughNote ends every action's description.
const passthroughNote = " Returns the URL and what changed in the page outline."

// Tools is the curated set, in the order a client lists them.
func Tools() []Tool {
	return []Tool{
		newTool("browser_navigate",
			"Open a URL. Returns the final URL and an outline (title, headings, counts of links, forms, tables). "+
				"Then use browser_read or browser_find; snapshot a part only for refs, screenshot only when layout matters.",
			props{"url": str}, []string{"url"}, (*Layer).navigate),
		newTool("browser_read", "The page, or the element at a CSS selector, as Markdown (or plain text), without scripts, styles and hidden parts.",
			props{"selector": str, "format": props{"type": "string", "enum": []string{"markdown", "text"}}, "max_chars": integer},
			nil, (*Layer).read),
		newTool("browser_table", "A table as JSON (columns, rows). index counts the tables in the selector (or page) from 0.",
			props{"selector": str, "index": integer}, nil, (*Layer).table),
		newTool("browser_find", "Interactive elements (links, buttons, fields) whose role, name or text contains query, with refs for actions.",
			props{"query": str}, []string{"query"}, (*Layer).find),
		newTool("browser_snapshot", "Accessibility snapshot. Default: interactive elements only; with scope_ref, the subtree under it. depth limits levels below scope_ref (or the page top).",
			props{"scope_ref": str, "depth": integer}, nil, (*Layer).snapshotTool),
		newTool("browser_changes", "Snapshot lines removed (-) and added (+) since the previous find, snapshot or changes call.",
			props{}, nil, (*Layer).changes),
		newTool("browser_click", "Click an element."+passthroughNote,
			props{"target": target, "doubleClick": boolean, "button": props{"type": "string", "enum": []string{"left", "right", "middle"}}},
			[]string{"target"}, passthrough("browser_click", nil)),
		newTool("browser_type", "Type text into a field; submit presses Enter."+passthroughNote,
			props{"target": target, "text": str, "submit": boolean}, []string{"target", "text"}, passthrough("browser_type", nil)),
		newTool("browser_fill_form", "Fill several fields at once."+passthroughNote,
			props{"fields": props{"type": "array", "items": props{
				"type": "object",
				"properties": props{
					"name": str, "target": target, "value": str,
					"type": props{"type": "string", "enum": []string{"textbox", "checkbox", "radio", "combobox", "slider"}},
				},
				"required": []string{"name", "type", "target", "value"},
			}}}, []string{"fields"}, passthrough("browser_fill_form", nil)),
		newTool("browser_select", "Select options in a dropdown."+passthroughNote,
			props{"target": target, "values": strList}, []string{"target", "values"}, passthrough("browser_select_option", nil)),
		newTool("browser_press", "Press a key (Enter, ArrowDown, a)."+passthroughNote,
			props{"key": str}, []string{"key"}, passthrough("browser_press_key", nil)),
		newTool("browser_wait_for", "Wait for text to appear or go, or for time seconds (at most 30)."+passthroughNote,
			props{"text": str, "textGone": str, "time": props{"type": "number"}}, nil, passthrough("browser_wait_for", clampWait)),
		newTool(dialogTool, "Accept or dismiss the open dialog (alert, confirm, prompt); prompt_text answers a prompt."+passthroughNote,
			props{"accept": boolean, "prompt_text": str}, []string{"accept"}, passthrough("browser_handle_dialog", dialogArgs)),
		newTool("browser_network", "Requests since the page loaded: xhr/fetch plus failed requests, static adds the rest (no finer type filter). Images, fonts, CSS, scripts and analytics left out; requests the grant blocked are only counted unless static. body adds each response body, cut at 64 KB.",
			props{"url_contains": str, "static": boolean, "body": boolean, "max": integer}, nil, (*Layer).network),
		newTool("browser_eval", "Run JavaScript in the page (an expression or () => ...); returns its JSON result.",
			props{"js": str}, []string{"js"}, (*Layer).eval),
		newTool("browser_screenshot", "A PNG of the viewport, or of the element at selector. Only when layout matters.",
			props{"selector": str}, nil, (*Layer).screenshot),
	}
}

// call runs the child's tool. A Go error is the session's (wrapped with
// the tool's name); a refusal comes back as a *childRefusal. Either way
// the page may have moved, so the handler's wrapper probes the URL after.
func (l *Layer) call(ctx context.Context, tool string, args map[string]any) (*mcp.CallToolResult, error) {
	l.touched = true
	res, err := l.c.Call(ctx, tool, args)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", tool, err)
	}
	if res.IsError {
		return nil, &childRefusal{tool: tool, text: resultText(res)}
	}
	return res, nil
}

// probeURL sets l.url and l.tabURLs from the child's tab list
// (browser_tabs list): the browser's own page.url() per tab, which page
// code cannot answer for, and which a dialog does not block. Unknown ("",
// nil) when the list is refused or cannot be read. Only a session error
// is returned (and leaves them unknown too).
func (l *Layer) probeURL(ctx context.Context) error {
	l.url, l.tabURLs, l.current = "", nil, -1
	res, err := l.call(ctx, "browser_tabs", map[string]any{"action": "list"})
	l.touched, l.probed = false, true
	var cr *childRefusal
	if errors.As(err, &cr) {
		l.logf("tab list refused (%d bytes): URL unknown", len(cr.text))
		return nil
	}
	if err != nil {
		return err
	}
	l.current, l.tabURLs = parseTabList(resultText(res))
	if l.current >= 0 {
		l.url = l.tabURLs[l.current]
	}
	if l.url == "" {
		l.logf("tab list named no single current tab with a URL (%d tabs): URL unknown", len(l.tabURLs))
	}
	return nil
}

// tabLine is the head of one line of the child's tab list (its
// renderTabsMarkdown): "- N:", " (current)" when it is, then " [".
var tabLine = regexp.MustCompile(`^- (\d+):( \(current\))? \[`)

// parseTabs reads the child's tab list: the reply must open with its
// Result section, whose "- N: [title](url)" lines are the tabs. The title
// is the page's, so a line is read strictly and fails closed: a trailing
// " [crashed]" is dropped, the line must end with ")", and it must hold
// "](" exactly once (a title or URL with its own makes it ambiguous);
// the URL must be absolute. urls has one entry per tab, "" when unknown;
// current is the one current tab's URL, "" unless exactly one is marked.
// A list that cannot be shown complete is no list (nil): see
// parseTabList.
func parseTabs(text string) (current string, urls []string) {
	i, urls := parseTabList(text)
	if i >= 0 {
		current = urls[i]
	}
	return current, urls
}

// parseTabList is parseTabs with the current tab's index (its position in
// urls, -1 unless exactly one is marked). The list fails closed (-1, nil:
// the grant check then treats the browser as off the grant) unless it can
// be shown complete, since a title could carry a line break that pushes
// a tab out of the Result section:
//   - every line of the Result section is a tab line, numbered 0, 1, ...
//     in order (blank lines only at its end);
//   - after it, a tab line or a "](" (the tail of a split tab line) only
//     in one "Open tabs" section listing the same URLs (in the Modal state
//     and Page sections, which carry page text, only a "](" line ending
//     in ")"); no second Result or Error section.
func parseTabList(text string) (current int, urls []string) {
	body, ok := strings.CutPrefix(text, "### Result\n")
	if !ok {
		return -1, nil
	}
	rest := ""
	if i := strings.Index(body, "\n### "); i >= 0 {
		body, rest = body[:i], body[i+1:]
	}
	current, urls, ok = strictTabs(body)
	if !ok || !tailConsistent(rest, urls) {
		return -1, nil
	}
	return current, urls
}

// strictTabs reads a tab section: ok only when every line is a tab line
// numbered in order (trailing blank lines aside) and there is one at least.
func strictTabs(body string) (current int, urls []string, ok bool) {
	current = -1
	currents := 0
	lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
	for i, line := range lines {
		m := tabLine.FindStringSubmatch(line)
		if m == nil || m[1] != strconv.Itoa(i) {
			return -1, nil, false
		}
		urls = append(urls, tabURL(strings.TrimSuffix(line, " [crashed]")))
		if m[2] != "" {
			currents++
			current = i
		}
	}
	if currents != 1 {
		current = -1
	}
	return current, urls, true
}

// tailConsistent reports whether the sections after the Result section
// show no sign of a tab the Result section missed: see parseTabList.
func tailConsistent(rest string, urls []string) bool {
	if rest == "" {
		return true
	}
	openTabs := 0
	for _, sec := range strings.Split("\n"+rest, "\n### ")[1:] {
		title, content, _ := strings.Cut(sec, "\n")
		switch title {
		case "Result", "Error":
			return false
		case "Open tabs":
			openTabs++
			_, listed, ok := strictTabs(content)
			if openTabs > 1 || !ok || !slices.Equal(listed, urls) {
				return false
			}
			continue
		}
		// A dialog message (Modal state) or the page title (Page) is page
		// text that may hold "](" on its own: there only a line shaped like
		// a split tab line's tail, ending "](<url>)", is a sign of a
		// missed tab. A Modal state line ends "can be handled by <tool>",
		// never ")". Elsewhere any "](" counts.
		textual := title == "Modal state" || title == "Page"
		for _, line := range strings.Split(content, "\n") {
			if tabLine.MatchString(line) {
				return false
			}
			if strings.Contains(line, "](") && (!textual || tabTailShaped(line)) {
				return false
			}
		}
	}
	return true
}

// tabTailShaped reports whether line could end a tab line split by a line
// break in its title: "](" and a ")" at the end (a crashed mark aside).
func tabTailShaped(line string) bool {
	return strings.Contains(line, "](") && strings.HasSuffix(strings.TrimSuffix(line, " [crashed]"), ")")
}

// tabURL is the URL of one tab line, "" when the line is ambiguous or the
// URL not absolute.
func tabURL(line string) string {
	if !strings.HasSuffix(line, ")") || strings.Count(line, "](") != 1 {
		return ""
	}
	u := line[strings.Index(line, "](")+2 : len(line)-1]
	if !absoluteURL(u) {
		return ""
	}
	return u
}

// absoluteURL reports whether s parses as an absolute URL.
func absoluteURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.IsAbs()
}

// shownURL is l.url for a result's URL line.
func (l *Layer) shownURL() string {
	if l.url == "" {
		return "unknown"
	}
	return l.url
}

// childFile runs the child's tool with a fresh scratch file as its
// "filename" and returns up to limit bytes of what the child wrote there
// (nil when nothing) and the file's size. The file is removed before it
// returns; one a cancelled call left for the child to write late goes
// with the next call's sweep, or Stop's.
func (l *Layer) childFile(ctx context.Context, tool string, args map[string]any, ext string, limit int64) ([]byte, int64, error) {
	if err := removeLeftovers(l.dir, scratchFilePrefix, ""); err != nil {
		l.logf("sweeping scratch leftovers: %v", err) // counts and errno only
	}
	name, err := newChildFile(l.dir, scratchFilePrefix, ext)
	if err != nil {
		return nil, 0, err
	}
	l.holdScratch(name)
	defer func() {
		// Release first: a file the child writes after the remove is then
		// no longer held, so the next sweep (or Stop's) collects it.
		l.holdScratch("")
		_ = os.Remove(name)
	}()
	a := maps.Clone(args)
	if a == nil {
		a = map[string]any{}
	}
	a["filename"] = name
	res, err := l.call(ctx, tool, a)
	if err != nil {
		return nil, 0, err
	}
	data, size, err := readChildFile(name, limit)
	missing := errors.Is(err, fs.ErrNotExist)
	if missing || (err == nil && size == 0 && tool == "browser_snapshot") {
		// A dialog or file chooser that opened during the tool cut it
		// short: the reply carries a Modal state section, the file is
		// missing (or, for a snapshot, written empty). Any other tool's
		// empty file is its value (an empty body), not a refusal.
		if modal := modalText(resultText(res)); modal != "" {
			l.logf("%s cut short by a modal state (%d bytes)", tool, len(modal))
			return nil, 0, &childRefusal{tool: tool, text: modal, dialog: true}
		}
	}
	if missing {
		// The child writes no file for a value that is not a string and
		// falsy (an undefined result, an absent body): no data.
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	l.logf("%s wrote %d bytes", tool, size)
	return data, size, nil
}

// childData is all of what the child wrote, refused past l.maxFile.
func (l *Layer) childData(ctx context.Context, tool string, args map[string]any, ext string) ([]byte, error) {
	data, size, err := l.childFile(ctx, tool, args, ext, l.maxFile)
	if err != nil {
		return nil, err
	}
	if size > l.maxFile {
		return nil, &pageFault{fmt.Sprintf("the browser wrote %d bytes, over the %d-byte limit", size, l.maxFile)}
	}
	return data, nil
}

// hiddenSentinel is what outerHTMLFunc returns for a hidden element (an
// outerHTML always starts with "<").
const hiddenSentinel = "hidden"

// outerHTMLFunc is the evaluate function that returns the outerHTML of
// the whole document (selector "") or of the first element matching
// selector: "" when none matches, hiddenSentinel when hidden: it or an
// ancestor carries the hidden attribute, aria-hidden or
// display:none, or it is itself visibility:hidden or collapse (visibility inherits,
// and a descendant may set it back to visible, so an ancestor's does not
// count).
// The selector goes in as a JSON string.
func outerHTMLFunc(selector string) string {
	if selector == "" {
		return "() => document.documentElement.outerHTML"
	}
	quoted, _ := json.Marshal(selector) // a string always marshals
	return fmt.Sprintf(`() => { const el = document.querySelector(%s); if (!el) return ""; `+
		`const v = getComputedStyle(el).visibility; if (v === "hidden" || v === "collapse") return "%s"; `+
		`for (let n = el; n; n = n.parentElement) { `+
		`if (n.hidden || n.getAttribute("aria-hidden") === "true" || getComputedStyle(n).display === "none") return "%s"; } `+
		`return el.outerHTML; }`, quoted, hiddenSentinel, hiddenSentinel)
}

// pageHTML is the outerHTML of selector (the document when ""), refused
// when no shown element matches.
func (l *Layer) pageHTML(ctx context.Context, selector string) (string, error) {
	data, err := l.childData(ctx, "browser_evaluate",
		map[string]any{"function": outerHTMLFunc(selector), "format": "string"}, ".html")
	if err != nil {
		return "", err
	}
	if selector == "" {
		return string(data), nil
	}
	switch string(data) {
	case "":
		return "", &pageFault{fmt.Sprintf("no element matches the selector %q", selector)}
	case hiddenSentinel:
		return "", &pageFault{fmt.Sprintf("no visible element matches the selector %q", selector)}
	}
	return string(data), nil
}

// outlineAfter is the page's outline as a result body after navigate or
// an action: the whole outline (whole) or the delta from the last one.
// The call already happened, so a page that does not answer, or answers
// with what cannot be read, only leaves the outline out; the next delta
// starts over. Session errors stay errors.
func (l *Layer) outlineAfter(ctx context.Context, whole bool) (string, error) {
	prev := l.outline
	l.outline = nil
	h, err := l.pageHTML(ctx, "")
	var o *outline
	if err == nil {
		o, err = pageOutline(h)
	}
	var pf *pageFault
	var cr *childRefusal
	if errors.As(err, &pf) || errors.As(err, &cr) {
		return "outline unavailable (the page did not answer)", nil
	}
	if err != nil {
		return "", err
	}
	l.outline = o
	if whole {
		return o.String(), nil
	}
	return outlineDelta(prev, o), nil
}

func (l *Layer) navigate(ctx context.Context, args map[string]any) (*mcp.CallToolResult, error) {
	u := argString(args, "url")
	if u == "" {
		return toolError("url is required"), nil
	}
	if l.allowed != nil {
		u = navigateURL(u)
		if !l.allowed(u) {
			// Refused before the child sees it; the page stays where it is.
			return toolError(shownHost(u) + " is outside the domains the owner granted; ask for a new grant (browser_close, then browser_open) to go there"), nil
		}
	}
	if _, err := l.call(ctx, NavigateTool, map[string]any{"url": u}); err != nil {
		return nil, err
	}
	o, err := l.outlineAfter(ctx, true)
	if err != nil {
		return nil, err
	}
	// The URL line is where the browser is after the outline read.
	if err := l.probeURL(ctx); err != nil {
		return nil, err
	}
	return l.pageResult("URL: "+l.shownURL()+"\n"+o, "md")
}

// maxWaitSeconds caps browser_wait_for's time.
const maxWaitSeconds = 30

// clampWait caps a wait's time at maxWaitSeconds; other args go as given.
func clampWait(args map[string]any) map[string]any {
	if t, ok := args["time"].(float64); ok && t > maxWaitSeconds {
		args = maps.Clone(args)
		args["time"] = float64(maxWaitSeconds)
	}
	return args
}

// dialogArgs is browser_dialog's arguments as the child's
// browser_handle_dialog takes them (promptText).
func dialogArgs(args map[string]any) map[string]any {
	out := map[string]any{"accept": argBool(args, "accept")}
	if t, ok := args["prompt_text"].(string); ok {
		out["promptText"] = t
	}
	return out
}

// passthrough forwards an action's arguments to the child's tool (through
// adjust when given, else unchanged), then reports the URL, a modal state
// if one opened and the outline delta.
func passthrough(childTool string, adjust func(map[string]any) map[string]any) handler {
	return func(l *Layer, ctx context.Context, args map[string]any) (*mcp.CallToolResult, error) {
		if adjust != nil {
			args = adjust(args)
		}
		res, err := l.call(ctx, childTool, args)
		if err != nil {
			return nil, err
		}
		modal := modalText(resultText(res))
		o, err := l.outlineAfter(ctx, false)
		if err != nil {
			return nil, err
		}
		if err := l.probeURL(ctx); err != nil {
			return nil, err
		}
		body := "URL: " + l.shownURL() + "\n"
		if modal != "" {
			body += "Modal state:\n" + modal + "\n"
		}
		return l.pageResult(body+o, "md")
	}
}

// modalEnd is the tail of the child's modal-state line (its
// renderModalStates: `- ["alert" dialog with message "…"]: can be handled
// by browser_handle_dialog`, `- [File chooser]: can be handled by …`).
var modalEnd = regexp.MustCompile(`\]: can be handled by [A-Za-z0-9_]+$`)

// modalText is a child result's Modal state section: the lines after its
// first "### Modal state" heading outside a ``` fence, through the last
// line ending like a modal-state line before the next "### " heading that
// follows one ("" when there is no such section). A dialog's message can
// hold its own "### " lines, so those are kept; what the child adds after
// the section (### Snapshot with a scratch link, ### Events) is not. A
// section with no such line ends at its next "### " heading.
func modalText(text string) string {
	lines := strings.Split(text, "\n")
	start, fenced := -1, false
	for i, line := range lines {
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
		}
		if !fenced && line == "### Modal state" {
			start = i + 1
			break
		}
	}
	if start < 0 {
		return ""
	}
	rest := lines[start:]
	end := -1
	for i, line := range rest {
		if modalEnd.MatchString(line) {
			end = i + 1
			continue
		}
		if end >= 0 && strings.HasPrefix(line, "### ") {
			break
		}
	}
	if end < 0 {
		end = len(rest)
		for i, line := range rest {
			if strings.HasPrefix(line, "### ") {
				end = i
				break
			}
		}
	}
	return strings.TrimSpace(strings.Join(rest[:end], "\n"))
}

// nonNegative refuses when any of keys is a negative number.
func nonNegative(args map[string]any, keys ...string) *mcp.CallToolResult {
	for _, k := range keys {
		if argInt(args, k, 0) < 0 {
			return toolError(k + " must not be negative")
		}
	}
	return nil
}

func (l *Layer) read(ctx context.Context, args map[string]any) (*mcp.CallToolResult, error) {
	format := argString(args, "format")
	if format != "" && format != "markdown" && format != "text" {
		return toolError(`format must be "markdown" or "text"`), nil
	}
	if refused := nonNegative(args, "max_chars"); refused != nil {
		return refused, nil
	}
	h, err := l.pageHTML(ctx, argString(args, "selector"))
	if err != nil {
		return nil, err
	}
	text, err := markdown(h, format == "text", argInt(args, "max_chars", defaultMaxChars))
	if err != nil {
		return nil, err
	}
	if text == "" {
		text = "(no text)"
	}
	ext := "md"
	if format == "text" {
		ext = "txt"
	}
	return l.pageResult(text, ext)
}

func (l *Layer) table(ctx context.Context, args map[string]any) (*mcp.CallToolResult, error) {
	if refused := nonNegative(args, "index"); refused != nil {
		return refused, nil
	}
	h, err := l.pageHTML(ctx, argString(args, "selector"))
	if err != nil {
		return nil, err
	}
	t, err := parseTable(h, argInt(args, "index", 0))
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(t)
	if err != nil {
		return nil, fmt.Errorf("encoding the table: %w", err)
	}
	return l.pageResult(string(b), "json")
}

// takeSnapshot has the child write the full snapshot to a scratch file and
// keeps it as browser_changes' base.
func (l *Layer) takeSnapshot(ctx context.Context) (string, error) {
	data, err := l.childData(ctx, "browser_snapshot", nil, ".yml")
	if err != nil {
		return "", err
	}
	l.snapshot, l.haveSnap = string(data), true
	return l.snapshot, nil
}

func (l *Layer) find(ctx context.Context, args map[string]any) (*mcp.CallToolResult, error) {
	q := strings.TrimSpace(argString(args, "query"))
	if q == "" {
		return toolError("query is required"), nil
	}
	snap, err := l.takeSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	found := findInSnapshot(snap, q)
	if found == "" {
		found = fmt.Sprintf("nothing interactive matches %q", q)
	}
	return l.pageResult(found, "yml")
}

func (l *Layer) snapshotTool(ctx context.Context, args map[string]any) (*mcp.CallToolResult, error) {
	if refused := nonNegative(args, "depth"); refused != nil {
		return refused, nil
	}
	snap, err := l.takeSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	ref := argString(args, "scope_ref")
	out, err := filterSnapshot(snap, ref, argInt(args, "depth", 0), ref == "")
	if err != nil {
		return toolError(err.Error()), nil
	}
	if out == "" {
		out = "(nothing interactive on the page)"
	}
	return l.pageResult(out, "yml")
}

func (l *Layer) changes(ctx context.Context, _ map[string]any) (*mcp.CallToolResult, error) {
	prev, had := l.snapshot, l.haveSnap
	snap, err := l.takeSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	if !had {
		return l.pageResult("no earlier snapshot: this one is the baseline for the next browser_changes", "txt")
	}
	return l.pageResult(snapshotChanges(prev, snap), "diff")
}

// requestLine is one line of the child's network list: "N. [METHOD] url ...".
var requestLine = regexp.MustCompile(`^(\d+)\. \[[A-Z]+\] (\S+)`)

// blockedByGrant marks a request --allowed-origins aborted: a sub-request
// outside the grant. Without static, the child hides only successful
// non-fetch requests, so these would fill the list; they are counted.
const blockedByGrant = "=> [FAILED] net::ERR_BLOCKED_BY_CLIENT"

func (l *Layer) network(ctx context.Context, args map[string]any) (*mcp.CallToolResult, error) {
	if refused := nonNegative(args, "max"); refused != nil {
		return refused, nil
	}
	contains := argString(args, "url_contains")
	limit := min(max(argInt(args, "max", defaultNetworkMax), 1), maxNetworkMax)
	static := argBool(args, "static")
	list, err := l.childData(ctx, "browser_network_requests", map[string]any{"static": static}, ".log")
	if err != nil {
		return nil, err
	}
	type request struct {
		line  string
		index int
	}
	var kept []request
	blocked := 0
	for _, line := range strings.Split(string(list), "\n") {
		m := requestLine.FindStringSubmatch(line)
		if m == nil || !strings.Contains(m[2], contains) {
			continue
		}
		if !static && strings.Contains(line, blockedByGrant) {
			blocked++
			continue
		}
		if droppedRequest(m[2]) {
			continue
		}
		idx, err := strconv.Atoi(m[1])
		if err != nil {
			continue // more digits than an int holds: not a line the child wrote
		}
		kept = append(kept, request{line, idx})
	}
	blockedLine := ""
	if blocked > 0 {
		blockedLine = fmt.Sprintf("%d requests outside the grant blocked", blocked)
	}
	if len(kept) == 0 {
		if blockedLine != "" {
			return l.pageResult("no matching requests\n"+blockedLine, "log")
		}
		return l.pageResult("no matching requests", "log")
	}
	shown := kept[:min(limit, len(kept))]
	var b strings.Builder
	for i, r := range shown {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(r.line)
	}
	if more := len(kept) - len(shown); more > 0 {
		fmt.Fprintf(&b, "\n(%d more not shown; raise max)", more)
	}
	if blockedLine != "" {
		b.WriteString("\n" + blockedLine)
	}
	if argBool(args, "body") {
		for _, r := range shown {
			body, err := l.responseBody(ctx, r.index)
			if err != nil {
				return nil, err
			}
			fmt.Fprintf(&b, "\n\n#%d response body%s", r.index, body)
		}
	}
	return l.pageResult(b.String(), "log")
}

// responseBody is one request's response body as browser_network shows
// it, after "#N response body": cut at maxBodyBytes (only that much is
// read), "binary" when not UTF-8 text, "unavailable" when the child or
// its file refuses. Only a session error is an error.
func (l *Layer) responseBody(ctx context.Context, index int) (string, error) {
	body, size, err := l.childFile(ctx, "browser_network_request",
		map[string]any{"index": index, "part": "response-body"}, ".txt", maxBodyBytes)
	var pf *pageFault
	var cr *childRefusal
	switch {
	case errors.As(err, &pf) || errors.As(err, &cr):
		return ": unavailable", nil
	case err != nil:
		return "", err
	case size == 0:
		return ": none", nil
	}
	text := string(body)
	if size > int64(len(body)) {
		text = cutRune(text)
	}
	if !utf8.ValidString(text) {
		return fmt.Sprintf(": binary, %d bytes", size), nil
	}
	if size > int64(len(body)) {
		return fmt.Sprintf(" (cut at %d of %d bytes):\n%s", maxBodyBytes, size, text), nil
	}
	return ":\n" + text, nil
}

// cutRune drops a rune cut in half at the end of s.
func cutRune(s string) string {
	for i := 0; i < utf8.UTFMax && len(s) > 0; i++ {
		r, n := utf8.DecodeLastRuneInString(s)
		if r != utf8.RuneError || n != 1 {
			break
		}
		s = s[:len(s)-1]
	}
	return s
}

// droppedExts are the static resources browser_network leaves out.
var droppedExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".avif": true, ".svg": true,
	".ico": true, ".bmp": true, ".woff": true, ".woff2": true, ".ttf": true, ".otf": true, ".eot": true,
	".css": true, ".js": true, ".mjs": true, ".map": true,
}

// analyticsDomains are trackers browser_network leaves out (the domain and
// its subdomains).
var analyticsDomains = []string{
	"google-analytics.com", "googletagmanager.com", "doubleclick.net", "segment.io", "segment.com",
	"mixpanel.com", "amplitude.com", "hotjar.com", "fullstory.com", "heap.io", "clarity.ms",
	"facebook.net", "plausible.io", "posthog.com",
}

// droppedRequest reports whether a request is an image, font, stylesheet,
// script (or its source map) or analytics call.
func droppedRequest(raw string) bool {
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "data:image/") || strings.HasPrefix(lower, "data:font/") {
		return true
	}
	u, err := url.Parse(lower)
	if err != nil {
		return false
	}
	if droppedExts[path.Ext(u.Path)] {
		return true
	}
	host := u.Hostname()
	for _, d := range analyticsDomains {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

func (l *Layer) eval(ctx context.Context, args map[string]any) (*mcp.CallToolResult, error) {
	js := argString(args, "js")
	if strings.TrimSpace(js) == "" {
		return toolError("js is required"), nil
	}
	out, err := l.childData(ctx, "browser_evaluate", map[string]any{"function": js, "format": "json"}, ".json")
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return l.pageResult("(no value)", "txt")
	}
	return l.pageResult(string(out), "json")
}

func (l *Layer) screenshot(ctx context.Context, args map[string]any) (*mcp.CallToolResult, error) {
	a := map[string]any{"type": "png"}
	if sel := argString(args, "selector"); sel != "" {
		a["target"] = sel
	}
	png, err := l.childData(ctx, "browser_take_screenshot", a, ".png")
	if err != nil {
		return nil, err
	}
	if len(png) == 0 {
		return toolError("the browser wrote no screenshot"), nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{Data: png, MIMEType: "image/png"}}}, nil
}

func argString(args map[string]any, key string) string {
	s, _ := args[key].(string)
	return s
}

func argBool(args map[string]any, key string) bool {
	b, _ := args[key].(bool)
	return b
}

// argInt reads a JSON number (float64 once decoded) or an int; def when
// absent or not a number.
func argInt(args map[string]any, key string, def int) int {
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	}
	return def
}
