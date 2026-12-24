package opencode

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/sessionfeed"
)

// trueChat is one chat as it really went, and what each source could show of
// it at every step. The oracles know its ids and nothing of the merge.
type trueChat struct {
	steps []chatStep
	order []string          // the entries' ids
	text  map[string]string // what each says at last
	turn  map[string]string // an answer's text or marker: the prompt that opened its turn
}

type chatStep struct {
	line   string        // logged at this step, "" none
	id     string        // the entry the line gives, "" none
	export []chatMessage // the export at this step, whole
}

type chatMessage struct {
	id, body   string   // body has one %s, for the items
	ids, items []string // of an answer; "" is the id of what shows nothing
	done       bool
}

func (m chatMessage) String() string {
	if len(m.ids) == 0 {
		return m.body
	}
	return fmt.Sprintf(m.body, strings.Join(m.items, ","))
}

const oddText = `{"type":"text","body":"changed"}`

// randomChat has prompts sent in the middle of an answer and delivered after
// it, short texts that repeat, pauses, subagents, and answers of a few texts.
// The recorded exports have no time on an item; timed is the other shape.
func randomChat(r *rand.Rand, timed bool) *trueChat {
	c := &trueChat{text: map[string]string{}, turn: map[string]string{}}
	var export []chatMessage
	var queue []string
	seq, now, n := int64(-1), int64(1000), 0
	stamp := func() string { return fmt.Sprint(1_797_275_000_000 + now*1000) }
	tick := func() {
		if now += 1 + r.Int64N(4); r.IntN(10) == 0 {
			now += 90
		}
	}
	next := func() string { n++; return fmt.Sprintf("msg_%d", n) }
	words := func() string { return []string{"yes", "go on", "ok", fmt.Sprint("text ", n)}[r.IntN(4)] }
	add := func(id, line string) {
		snap := slices.Clone(export)
		for i := range snap {
			snap[i].ids, snap[i].items = slices.Clone(snap[i].ids), slices.Clone(snap[i].items)
		}
		c.steps = append(c.steps, chatStep{line: line, id: id, export: snap})
	}
	log := func(id, kind, data string) {
		seq++
		add(id, strings.Replace(ev(seq, kind, data), fmt.Sprint(1_797_275_000_000+seq*1000), stamp(), 1))
	}
	send := func() string {
		tick()
		id := next()
		c.text[id] = words()
		log(id, "session.inbox.enqueued", fmt.Sprintf(`{"inboxID":%q,"item":{"type":"user","payload":{"text":%q,"files":[],"agents":[]}}}`, id, c.text[id]))
		queue = append(queue, id)
		return id
	}
	deliver := func() {
		for _, id := range queue {
			tick()
			export = append(export, chatMessage{id: id, body: strings.ReplaceAll(exportTyped(id, c.text[id]), "1797275000000", stamp())})
			c.order = append(c.order, id)
		}
		queue = nil
	}
	for range 2 + r.IntN(3) {
		opening := send()
		deliver()
		log("", "session.execution.started", `{}`)
		for left := 1 + r.IntN(2); left > 0 || len(queue) > 0; left-- {
			deliver()
			tick()
			id := next()
			at := len(export)
			export = append(export, chatMessage{id: id, body: fmt.Sprintf(`{"id":%q,"type":"assistant","time":{"created":%s},"content":[%%s]}`, id, stamp()), ids: []string{""}, items: []string{`{"type":"reasoning"}`}})
			m := &export[at]
			put := func(id, format string, args ...any) {
				item := fmt.Sprintf(format, args...)
				if timed {
					item = item[:len(item)-1] + `,"time":{"created":` + stamp() + `}}`
				}
				m.ids, m.items = append(m.ids, id), append(m.items, item)
			}
			log("", "session.step.started", fmt.Sprintf(`{"assistantMessageID":%q}`, id))
			for ordinal := range 1 + r.IntN(3) {
				tick()
				if r.IntN(5) == 0 { // a subagent between two texts
					child := fmt.Sprintf("ses_%d", n*10+ordinal)
					marker, meta := markerPrefix+child, fmt.Sprintf(`{"sessionID":%q,"status":"completed"}`, child)
					put(marker, `{"type":"tool","id":"call_%s","name":"subagent","state":{"status":"completed","input":{"description":"look"},"metadata":%s}}`, child, meta)
					c.order, c.turn[marker], c.text[marker] = append(c.order, marker), opening, ""
					log("", "session.tool.input.started", fmt.Sprintf(`{"id":"call_%s","name":"subagent"}`, child))
					log(marker, "session.tool.success", fmt.Sprintf(`{"id":"call_%s","metadata":%s}`, child, meta))
				}
				text := textID(id, ordinal)
				c.order, c.turn[text], c.text[text] = append(c.order, text), opening, words()
				put(text, `{"type":"text","text":%q}`, c.text[text][:1])
				add("", "")
				if r.IntN(3) == 0 {
					send()
				}
				tick()
				last := len(m.items) - 1
				m.ids, m.items = m.ids[:last], m.items[:last]
				put(text, `{"type":"text","text":%q}`, c.text[text])
				log(text, "session.text.ended", fmt.Sprintf(`{"assistantMessageID":%q,"ordinal":%d,"text":%q}`, id, ordinal, c.text[text]))
			}
			m.done = true
			m.body = strings.Replace(m.body, `},"content"`, `,"completed":1},"content"`, 1)
			log("", "session.step.ended", fmt.Sprintf(`{"assistantMessageID":%q}`, id))
		}
		log("", "session.execution.succeeded", `{}`)
	}
	return c
}

func ids(es []sessionfeed.Entry) []string {
	out := make([]string, 0, len(es))
	for _, e := range es {
		if !strings.Contains(e.ID, ":feed-") { // a notice is no part of the chat
			out = append(out, e.ID)
		}
	}
	return out
}

// check: got is the chat with exactly the ids want, each once and with its
// own words, texts and markers in their true order, and none above the prompt
// that opened its turn.
func (c *trueChat) check(t *testing.T, want map[string]bool, got []sessionfeed.Entry) {
	t.Helper()
	at := map[string]int{}
	for i, e := range got {
		if strings.Contains(e.ID, ":feed-") {
			continue
		}
		if _, twice := at[e.ID]; twice || !want[e.ID] || c.text[e.ID] != e.Text {
			t.Fatalf("%s %q: shown twice %v, a source has it %v, it says %q", e.ID, e.Text, twice, want[e.ID], c.text[e.ID])
		}
		at[e.ID] = i
	}
	for id := range want {
		if _, shown := at[id]; !shown {
			t.Fatalf("%s is lost", id)
		}
	}
	last := map[string]int{} // of each answer
	for _, id := range c.order {
		i, shown := at[id]
		if !shown || c.turn[id] == "" {
			continue
		}
		if p, ok := at[c.turn[id]]; ok && i < p {
			t.Fatalf("%s is above %s, which opened its turn", id, c.turn[id])
		}
		if answer, _, isText := strings.Cut(id, ":"); isText && !strings.HasPrefix(id, markerPrefix) {
			if before, ok := last[answer]; ok && i < before {
				t.Fatalf("%s is above a text before it", id)
			}
			last[answer] = i
		}
	}
}

// Whatever two sources of one chat miss, their merge shows every entry either
// can give once and in its place, and what is logged later moves nothing.
func TestOpenCodeFeedMergeProperties(t *testing.T) {
	const newer = `"version":99`
	var alone, lost, late int
	for seed := range uint64(1500) {
		r := rand.New(rand.NewPCG(seed, 3395))
		c := randomChat(r, seed%3 == 0)
		cut := 1 + r.IntN(len(c.steps))
		// The export leaves out a message, or has one of another shape.
		var messages []string
		exported, half := map[string]bool{}, map[string]bool{}
		for _, m := range c.steps[cut-1].export {
			if r.IntN(10) == 0 {
				continue
			}
			for i, id := range m.ids {
				switch {
				case strings.HasPrefix(id, m.id) && !m.done && i == len(m.ids)-1:
					half[id] = true // or all of it: an export cannot say
				case strings.HasPrefix(id, m.id) && r.IntN(10) == 0:
					m.items[i] = oddText
				case id != "":
					exported[id] = true
				}
			}
			if len(m.ids) == 0 {
				exported[m.id] = true
			}
			messages = append(messages, m.String())
		}
		// The log has holes and lines of a newer OpenCode. One the export has
		// too can be logged late, or a second time.
		var before, after []chatStep
		lossy := r.IntN(4)
		for i, s := range c.steps {
			if s.line == "" {
				continue
			}
			to := &before
			if i >= cut {
				to = &after
			}
			switch {
			case r.IntN(10) < lossy:
				if r.IntN(3) == 0 && s.id != "" {
					s.id, s.line = "", strings.Replace(strings.Replace(s.line, `"version":1`, newer, 1), `"version":2`, newer, 1)
					*to = append(*to, s)
				}
			case exported[s.id] && r.IntN(12) == 0:
				late++
				after = append(after, s)
			default:
				*to = append(*to, s)
				if exported[s.id] && r.IntN(12) == 0 {
					after = append(after, s)
				}
			}
		}
		for i := len(before) - 1; i >= 0; i-- { // or only after its next lines
			if s := before[i]; exported[s.id] && r.IntN(12) == 0 {
				late++
				before = slices.Insert(slices.Delete(before, i, i+1), i+r.IntN(min(4, len(before)-i)), s)
			}
		}
		want := map[string]bool{}
		exp, log := newMapper(feedConv), newMapper(feedConv)
		scan := func(steps ...chatStep) {
			for _, s := range steps {
				var l logLine
				require.NoError(t, json.Unmarshal([]byte(s.line), &l))
				log.event(l)
				if s.id != "" {
					want[s.id] = true
				}
			}
		}
		if !t.Run(fmt.Sprint(seed), func(t *testing.T) {
			defer func() {
				if t.Failed() {
					t.Log("log")
					for _, s := range before {
						t.Log(s.line)
					}
					t.Logf("export\n%s\nlater", strings.Join(messages, "\n"))
					for _, s := range after {
						t.Log(s.line)
					}
				}
			}()
			require.NoError(t, decodeMessages(json.NewDecoder(strings.NewReader("["+strings.Join(messages, ",")+"]")), exp))
			scan(before...)
			log.exportEnded()
			exp.settle(log)
			for id := range exported {
				if !want[id] {
					lost++
				}
				want[id] = true
			}
			alone += len(want) - len(exported)
			show := func() []sessionfeed.Entry {
				es := merge(exp, log).entries
				require.Equal(t, es, merge(exp, log).entries, "the same input")
				// Half a text is no entry yet: either answer is right.
				c.check(t, want, slices.DeleteFunc(slices.Clone(es), func(e sessionfeed.Entry) bool { return half[e.ID] && !want[e.ID] }))
				return es
			}
			placed := ids(show())
			for _, s := range after {
				scan(s)
				now := ids(show())
				require.Equal(t, placed, slices.DeleteFunc(slices.Clone(now), func(id string) bool { return !slices.Contains(placed, id) }), "a line moved an entry")
				placed = now
			}
		}) {
			return
		}
	}
	require.Greater(t, alone, 500, "the log has entries of its own")
	require.Greater(t, lost, 500, "and the export")
	require.Greater(t, late, 250, "and lines come late")
}

// The same through the reader: a log and an export that grow while the chat
// is read, with holes, a plugin that dies, a pane that is opened again and
// another process. In the end each caller has the whole chat.
func TestOpenCodeFeedReadsARandomChat(t *testing.T) {
	for seed := range uint64(12) {
		for _, name := range []string{"a process per read", "one reader with a cursor", "a host's whole reads"} {
			t.Run(fmt.Sprint(seed, " ", name), func(t *testing.T) {
				t.Parallel()
				r := rand.New(rand.NewPCG(seed, 99))
				c := randomChat(r, seed%3 == 0)
				lossy, dies := r.IntN(3), len(c.steps)
				if seed%4 == 0 {
					dies = r.IntN(dies)
				}
				g := newFeedRig(t, opencodetest.Script{exportCall: {Stdout: exportOf()}})
				g.write(t)
				by, out := callers(g)[name], filepath.Join(filepath.Dir(g.bin), "1.out")
				for i := 0; i < len(c.steps); {
					for range 1 + r.IntN(6) {
						if i == len(c.steps) {
							break
						}
						if i < dies && r.IntN(12) >= lossy {
							g.add(t, c.steps[i].line)
						}
						messages := make([]string, len(c.steps[i].export))
						for n, m := range c.steps[i].export {
							messages[n] = m.String()
						}
						require.NoError(t, os.WriteFile(out, []byte(exportOf(messages...)), 0o600))
						i++
					}
					g.at = g.at.Add([]time.Duration{pollEvery, pollEvery, pollEvery, midwayEvery + pollEvery}[r.IntN(4)])
					by.read(t)
				}
				g.at = g.at.Add(2 * reopened)
				g.idle()
				by.read(t)
				g.restart()
				by.poll(t, 4*pollEvery)
				want := map[string]bool{}
				for _, id := range c.order {
					want[id] = true
				}
				c.check(t, want, by.shown)
				g.read(t, nil) // the first read of a chat is not held up by an export
				c.check(t, want, g.read(t, nil).Entries)
			})
		}
	}
}
