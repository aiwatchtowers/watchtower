package acpkit

import "encoding/json"

// TurnLimit counts the model turns (responses) of one Prompt by its Steps;
// ACP tells none. Take a new one for each Prompt, and call it from one
// goroutine.
//
// With a Marker and an agent that sends them, each marker is a turn and
// nothing else is. The first one stands for the turn that is on, so an agent
// may send it ahead of its response's text or behind it.
//
// Until the first marker the stream is counted. A message and its thoughts
// carry one id, so an unseen id is a new turn. A tool carries none and belongs
// to the turn that announced it, however late it runs: one announced behind a
// returned tool, with no new id since, is of the next. The same holds for a
// message without an id. Known limits of that rule: tools of one message that
// are announced one after the other, each behind the return of the last, count
// as a turn each, so the call could stop early. It stops late only when a tool
// never returned: turns that carry no message id are not counted then.
type TurnLimit struct {
	// Max is the turns a call may have; 0 = no limit.
	Max int
	// MessageID is the message a StepMessage's ID belongs to; nil = the ID.
	MessageID func(id string) string
	// Marker tells whether a usage_update stands for one model response;
	// nil = none does.
	Marker func(usage json.RawMessage) bool

	turns    int
	marked   bool            // a marker came
	seen     map[string]bool // message ids
	named    bool            // the turn has its id
	running  map[string]bool // tools that started and did not return
	returned bool            // a tool of the turn did
}

// Turns is how many turns have begun.
func (l *TurnLimit) Turns() int { return l.turns }

// Passed counts s and reports whether the call is over its limit.
func (l *TurnLimit) Passed(s Step) bool {
	switch {
	case s.Kind == StepUsage:
		if l.Marker != nil && l.Marker(s.Usage) {
			if l.marked || l.turns == 0 {
				l.turns++
			}
			l.marked = true
		}
	case !l.marked:
		l.stream(s)
	}
	return l.Max > 0 && l.turns > l.Max
}

func (l *TurnLimit) next(named bool) {
	l.turns, l.named, l.returned = l.turns+1, named, false
}

// stream counts s by what the turn shows.
func (l *TurnLimit) stream(s Step) {
	if l.seen == nil {
		l.seen, l.running = map[string]bool{}, map[string]bool{}
	}
	behind := l.turns == 0 || l.returned && len(l.running) == 0
	switch s.Kind {
	case StepMessage:
		id := s.ID
		if l.MessageID != nil {
			id = l.MessageID(id)
		}
		switch {
		case id == "":
			if behind {
				l.next(false)
			}
		case l.seen[id]:
		case l.turns > 0 && !l.named && !l.returned: // the id of the turn that is on
			l.named = true
		default:
			l.next(true)
		}
		l.seen[id] = true
	case StepAnnounced:
		if behind {
			l.next(false)
		}
	case StepStarted:
		l.running[s.ID] = true
	case StepEnded:
		delete(l.running, s.ID)
		l.returned = true
	case StepUsage: // Passed has it
	}
}
