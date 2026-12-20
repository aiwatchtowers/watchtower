package agentbrowser

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// maxPhoneAnswer bounds a grant answer from the phone: room for some 250
// domains in Other.
const maxPhoneAnswer = 8 << 10

// grantOptions are the grant question's labels, as the card lists them.
var grantOptions = []string{optSaved, optChrome, optFirefox, optNone}

// PhoneGrantAnswer is a browser_grant answer from the owner's phone as the
// patch `{"answer": …}` the approve takes, still without the owner's mark
// (tools.Registry.OwnerPatch). It is stricter than the Mac's path: one
// answer to the access question with one known option, plus the edited
// domains in other, and no other key at all — so a phone can never say who
// answered. The answer is encoded anew, so nothing but those fields passes.
func PhoneGrantAnswer(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) > maxPhoneAnswer {
		return nil, errors.New("the answer is too long: shorten the list of sites")
	}
	type answer struct {
		ID     string   `json:"id"`
		Labels []string `json:"labels"`
		Other  string   `json:"other"`
	}
	var a struct {
		Answers []answer `json:"answers"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return nil, fmt.Errorf("the answer does not read as a browser grant: %w", err)
	}
	if len(a.Answers) != 1 || a.Answers[0].ID != grantQuestionID || len(a.Answers[0].Labels) != 1 {
		return nil, errors.New("the answer must pick one of the card's options")
	}
	if !slices.Contains(grantOptions, a.Answers[0].Labels[0]) {
		return nil, errors.New("the answer names an unknown option")
	}
	return json.Marshal(map[string]any{"answer": a})
}
