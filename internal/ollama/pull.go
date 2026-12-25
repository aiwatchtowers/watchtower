package ollama

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const (
	// maxPullLine bounds one line of the progress stream.
	maxPullLine = 1 << 20
	// maxPullMessage bounds Ollama's message, in characters: it is shown.
	maxPullMessage = 500
)

// PullProgress is how far a download is, summed over the parts Ollama has
// named so far. Ollama names them one after the other, so Total can grow.
type PullProgress struct {
	Status      string
	Done, Total int64
}

// PullError is a download that Ollama itself gave up, in its words.
type PullError struct{ Message string }

func (e *PullError) Error() string { return "ollama /api/pull: " + e.Message }

// pullLine is one line of Ollama's progress stream.
type pullLine struct {
	Status    string `json:"status"`
	Digest    string `json:"digest"`
	Total     int64  `json:"total"`
	Completed int64  `json:"completed"`
	Error     string `json:"error"`
}

// Pull has the Ollama server at baseURL download model and calls progress for
// each line of its answer; a nil error means that Ollama has the model. It has
// no time limit: a caller that sees no progress cancels ctx, and Ollama stops
// too. What Ollama already has stays there, and the next Pull goes on from it.
// An address that is not loopback gets no request; AnswerOf reads its error as
// AnswerElsewhere.
func Pull(ctx context.Context, baseURL, model string, progress func(PullProgress)) error {
	a := newNativeAPI(checkClient, baseURL)
	local, err := a.isLoopback()
	if err != nil {
		return err
	}
	if !local {
		return fmt.Errorf("the ollama address is %w", errElsewhere)
	}
	body, err := json.Marshal(map[string]any{"model": model, "stream": true})
	if err != nil {
		return fmt.Errorf("ollama /api/pull: marshaling request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.root+"/api/pull", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("ollama /api/pull: creating request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return fmt.Errorf("ollama /api/pull: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, maxPullLine))
		var line pullLine
		if json.Unmarshal(b, &line) == nil && line.Error != "" {
			return newPullError(line.Error)
		}
		return fmt.Errorf("ollama /api/pull returned HTTP %d", resp.StatusCode)
	}
	return readPull(resp.Body, progress)
}

func readPull(stream io.Reader, progress func(PullProgress)) error {
	type part struct{ done, total int64 }
	parts := map[string]part{}
	lines := bufio.NewScanner(stream)
	lines.Buffer(nil, maxPullLine)
	for lines.Scan() {
		if len(bytes.TrimSpace(lines.Bytes())) == 0 {
			continue
		}
		var line pullLine
		if err := json.Unmarshal(lines.Bytes(), &line); err != nil {
			return fmt.Errorf("ollama /api/pull: decoding the answer: %w", err)
		}
		if line.Error != "" {
			return newPullError(line.Error)
		}
		if line.Digest != "" {
			parts[line.Digest] = part{line.Completed, line.Total}
		}
		sum := PullProgress{Status: line.Status}
		for _, p := range parts {
			sum.Done += p.done
			sum.Total += p.total
		}
		progress(sum)
		if line.Status == "success" {
			return nil
		}
	}
	if err := lines.Err(); err != nil {
		return fmt.Errorf("ollama /api/pull: reading the answer: %w", err)
	}
	return errors.New("ollama /api/pull: the answer ended before the download did")
}

func newPullError(message string) error {
	text := []rune(strings.Join(strings.Fields(message), " "))
	return &PullError{Message: string(text[:min(len(text), maxPullMessage)])}
}
