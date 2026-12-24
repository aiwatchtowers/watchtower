package memory

import (
	"errors"
	"slices"

	"watchtower/internal/localonly"
)

// A Slack prompt too long for the local model is asked again at once in
// smaller parts: a batch as its halves, a single window as its older and its
// newer half. Nothing is lost and nothing is counted, and the watermark follows
// each finished part (MEM-04). Only a window that cannot be cut has failed; it
// spends its attempt budget like any other (extract_budget.go). A cloud call
// never ends with this error.

// tooLongForLocal reports whether the prompt did not fit the local model.
func tooLongForLocal(err error) bool {
	var item *localonly.ItemError
	return errors.As(err, &item) && item.Kind == localonly.TooLong
}

// smallerExtract returns what to ask the local model in place of the batch it
// was too short for, none when err is another one or there is nothing smaller.
// A window that is cut keeps its older half and the newer one is appended, in
// the copy of the windows that is returned.
func smallerExtract(windows []runWindow, idxs []int, err error) (grown []runWindow, smaller [][]int) {
	if !tooLongForLocal(err) {
		return windows, nil
	}
	if mid := len(idxs) / 2; mid > 0 {
		return windows, [][]int{idxs[:mid], idxs[mid:]}
	}
	i := idxs[0]
	older, newer, ok := windows[i].cut()
	if !ok {
		return windows, nil
	}
	grown = append(slices.Clone(windows), newer)
	grown[i] = older
	return grown, [][]int{{i}, {len(windows)}}
}

// cut splits the window near its middle, between two seconds: the watermark
// counts whole ones, so it could not follow a half that ends inside one. False
// when all its messages are of one second.
func (w runWindow) cut() (older, newer runWindow, ok bool) {
	at := 0
	for i := 1; i < len(w.tsUnix); i++ {
		if w.tsUnix[i] == w.tsUnix[i-1] {
			continue
		}
		if at > 0 && i > len(w.tsUnix)/2 {
			break
		}
		at = i
	}
	if at == 0 {
		return w, runWindow{}, false
	}
	older, newer = w, w
	older.Messages, newer.Messages = w.Messages[:at], w.Messages[at:]
	older.tsUnix, newer.tsUnix = w.tsUnix[:at], w.tsUnix[at:]
	return older, newer, true
}
