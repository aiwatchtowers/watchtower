// Package ollama stands for the real one, whose Do sends model requests.
package ollama

import "net/http"

const chatPath = "/v1/chat/completions"

// Do is in the test's list as the transport: not reported. Its callers are.
func Do(c *http.Client, req *http.Request) (*http.Response, error) { return c.Do(req) }

// chat calls Do inside its own package and records nothing: reported.
func chat(c *http.Client, req *http.Request) error {
	resp, err := Do(c, req)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}
