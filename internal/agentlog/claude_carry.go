package agentlog

import "encoding/json"

// laneCarry is one session's state between its calls that a read hands to
// the next one (agent_log_files.carry): whether its next request keeps every
// thinking block, and the insert bytes by class since its last call. Class
// names and byte counts only (AGENTLOG-01).
type laneCarry struct {
	Keep    bool             `json:"keep,omitempty"`
	Pending map[string]int64 `json:"pending,omitempty"`
}

// encodeCarry is the parser's state at the end of a read, ” when nothing
// waits for a call.
func encodeCarry(keep map[string]bool, pending map[string]map[string]int64) string {
	out := map[string]laneCarry{}
	for sid, k := range keep {
		if k {
			c := out[sid]
			c.Keep = true
			out[sid] = c
		}
	}
	for sid, m := range pending {
		if len(m) > 0 {
			c := out[sid]
			c.Pending = m
			out[sid] = c
		}
	}
	if len(out) == 0 {
		return ""
	}
	b, _ := json.Marshal(out) // maps of strings, bools and ints always marshal
	return string(b)
}

// decodeCarry seeds keep and pending from a stored carry; false when s does
// not parse (the read then starts with nothing carried).
func decodeCarry(s string, keep map[string]bool, pending map[string]map[string]int64) bool {
	if s == "" {
		return true
	}
	var in map[string]laneCarry
	if json.Unmarshal([]byte(s), &in) != nil {
		return false
	}
	for sid, c := range in {
		if c.Keep {
			keep[sid] = true
		}
		if len(c.Pending) > 0 {
			pending[sid] = c.Pending
		}
	}
	return true
}
