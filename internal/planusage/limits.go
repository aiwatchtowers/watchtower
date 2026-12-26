package planusage

import (
	"bytes"
	"encoding/json"
	"errors"
)

// DecodeWindowLimits validates stored quota/projection values without inventing
// absent windows. Rate sanitization belongs to public eligibility, not storage.
func DecodeWindowLimits(text string) ([]WindowLimit, error) {
	limits := []WindowLimit{}
	if err := json.Unmarshal([]byte(text), &limits); err != nil || limits == nil {
		return nil, errors.New("plan usage: malformed stored limits")
	}
	var raw []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		return nil, errors.New("plan usage: malformed stored limits")
	}
	seen := map[string]bool{}
	for i, l := range limits {
		if value, ok := raw[i]["percent"]; !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil, errors.New("plan usage: missing stored percent")
		}
		var projection map[string]json.RawMessage
		if err := json.Unmarshal(raw[i]["projection"], &projection); err != nil {
			return nil, errors.New("plan usage: malformed stored projection")
		}
		if value, ok := projection["rate_per_hour"]; !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil, errors.New("plan usage: missing stored rate")
		}
		if l.Key == "" || seen[l.Key] || !PercentValid(l.Percent) || !validProjectionState(l.Projection.State) {
			return nil, errors.New("plan usage: invalid stored limit")
		}
		seen[l.Key] = true
	}
	return limits, nil
}
