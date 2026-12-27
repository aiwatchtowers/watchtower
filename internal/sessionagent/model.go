package sessionagent

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
)

// TranscriptModel scans a bounded-record snapshot, retaining the most recent
// actual model and excluding subagents and synthetic assistant messages.
func TranscriptModel(ctx context.Context, path string, codex bool) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	// Read the whole snapshot: a long tool turn may have its sole model record
	// arbitrarily far before EOF. Buffer size remains bounded per JSONL record.
	scanner := bufio.NewScanner(io.LimitReader(f, info.Size()))
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	var model, fallback string
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		var record struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
			Model       string `json:"model"`
			Payload     struct {
				Model string `json:"model"`
			} `json:"payload"`
			Message struct {
				Model string `json:"model"`
			} `json:"message"`
		}
		if json.Unmarshal(scanner.Bytes(), &record) != nil || record.IsSidechain {
			continue
		}
		if codex {
			if record.Type == "turn_context" && strings.TrimSpace(record.Payload.Model) != "" {
				model = record.Payload.Model
			}
			if record.Type == "session_meta" {
				fallback = record.Payload.Model
				if fallback == "" {
					fallback = record.Model
				}
			}
		} else if record.Type == "assistant" && record.Message.Model != "" && record.Message.Model != "<synthetic>" {
			model = record.Message.Model
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	if model == "" {
		model = fallback
	}
	return strings.TrimSpace(model), nil
}
