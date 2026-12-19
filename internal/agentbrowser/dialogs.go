package agentbrowser

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"watchtower/internal/browserwire"
)

// dialog is an alert, confirm, prompt or beforeunload a page opened while a
// command ran. The Desktop closed it and caps how many it tells and how long.
type dialog struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// send is client.Call that also keeps the dialogs beside the result, so
// every verb tells them whatever it reads of the result itself.
func (c *call) send(ctx context.Context, cmd string, args, out any) error {
	var raw json.RawMessage
	if err := c.client.Call(ctx, cmd, args, &raw); err != nil {
		return err
	}
	c.keepDialogs(cmd, raw)
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return failed("Watchtower's answer to %s could not be read: %v", cmd, err)
	}
	return nil
}

// keepDialogs adds the dialogs of cmd's result raw to c's. Unreadable ones
// are logged without their text: they are no reason to lose the answer.
func (c *call) keepDialogs(cmd string, raw json.RawMessage) {
	var in struct {
		Dialogs json.RawMessage `json:"dialogs"`
	}
	if json.Unmarshal(raw, &in) != nil || in.Dialogs == nil {
		return // no object (cookies are a list), or none opened
	}
	var got []dialog
	if err := json.Unmarshal(in.Dialogs, &got); err != nil {
		c.deps.Logf("agentbrowser: the dialogs of %s could not be read", cmd)
		return
	}
	c.dialogs = append(c.dialogs, got...)
}

// dialogText is c's dialogs as page content, one line each, "" without one.
// The text is the page's: quoted, so a line break or a control character in
// it starts no line of its own, and inside the marker.
func (c *call) dialogText() string {
	if len(c.dialogs) == 0 {
		return ""
	}
	lines := make([]string, len(c.dialogs))
	for i, d := range c.dialogs {
		lines[i] = "page dialog: " + d.Kind + " " + strconv.Quote(d.Text)
	}
	return wrapPage(newNonce(), strings.Join(lines, "\n"))
}

// withDialogs adds the page's dialogs to what the verb answers: to the
// result's text, or to the message of a failure, whose code stays.
func (c *call) withDialogs(res Result, err error) (Result, error) {
	said := c.dialogText()
	if said == "" {
		return res, err
	}
	if err == nil {
		res.Text = strings.TrimSuffix(res.Text, "\n") + "\n" + said
		return res, nil
	}
	var we *browserwire.Error
	if errors.As(err, &we) {
		err = &browserwire.Error{Code: we.Code, Message: we.Message + "\n" + said}
	}
	return res, err
}
