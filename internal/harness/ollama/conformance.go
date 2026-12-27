package ollama

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
)

// The module's side of the harness conformance suite
// (internal/harness/conformance): the recorded-answer replay its failure
// cells run, and the cells it declares it cannot pass.

// ReplayFailure is the error a call returns for the server's recorded HTTP
// answer (status line, headers, body), read the way the client reads a
// non-200 answer: the status and the first KiB of the body.
func (Module) ReplayFailure(recorded []byte) error {
	resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(recorded)), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	return statusFailure(resp.StatusCode, b)
}

// notOnOwnServer is why a cell the hosted-API paths pass is no cell of the
// owner's own server.
const notOnOwnServer = "the owner's own Ollama server has no subscription quota"

// unsupported are the conformance cells Ollama cannot pass, with why. Its
// LLM cells are the union of its two transport rows: ollama (batch,
// stream) and runtime-b (stream, chat, the own tool loop).
var unsupported = map[string]string{
	"llm/batch/fail-quota":      notOnOwnServer,
	"llm/stream/fail-quota":     notOnOwnServer,
	"llm/chat/fail-quota":       notOnOwnServer,
	"failure/quota":             notOnOwnServer,
	"llm/batch/oversized-line":  "an HTTP JSON answer has no line cap; the oversized-line guard is a CLI stdout case",
	"llm/stream/oversized-line": "an HTTP JSON answer has no line cap; the oversized-line guard is a CLI stdout case",
	"llm/chat/oversized-line":   "an HTTP JSON answer has no line cap; the oversized-line guard is a CLI stdout case",
	"llm/batch/usage-cache":     "Ollama reports no prompt-cache tokens",
	"llm/stream/usage-cache":    "Ollama reports no prompt-cache tokens",
	"llm/chat/usage-cache":      "Ollama reports no prompt-cache tokens",
	"llm/stream/read-folder":    "neither Ollama row reads a folder: the plain stream has no tools and runtime B has no folder tool",
	"llm/chat/image":            "runtime B sends no image to the model",
	"llm/chat/pdf":              "runtime B sends no PDF to the model",
	"llm/chat/web-search":       "the owner's own server has no web search",
	"setup/install-recipe":      "the server is the owner's own, at a URL in Settings: there is no CLI to install",
	"setup/login":               "the server is the owner's own: there is no sign-in",
	"setup/auth/signed_in":      "the server is the owner's own: there is no sign-in, the state is always unknown",
	"setup/auth/signed_out":     "the server is the owner's own: there is no sign-in, the state is always unknown",
	"setup/auth/not-installed":  "the server is the owner's own: there is no binary, the state is always unknown",
}
