package sessionhost

import (
	"context"
	"testing"
)

// The Return is a write of its own after the paste, and nothing but it
// submits: a delivery cut before it leaves the text in the composer, and the
// next one types beside it without a Return.
func TestAgyComposerSubmitLast(t *testing.T) {
	st := newStub(t, Options{}, "agy", rawEchoAgent)
	cl := st.hub()
	req := st.req("one\ntwo")
	req.KeepLineBreaks = true

	var atCheck []byte
	wantOutcome(t, st.deliver(cl, req, func(context.Context) DeliverCheckReplyMsg {
		atCheck = st.waitRing(string(pasteEnd))[st.from:]
		return okCheck(context.Background())
	}), OutcomeSubmitted, "")
	wantBytes(t, atCheck, paste("one\ntwo"), "before the Return")
	wantBytes(t, st.written(), cat(paste("one\ntwo"), []byte("\r")), "a whole delivery")

	cut := func(context.Context) DeliverCheckReplyMsg { return DeliverCheckReplyMsg{} }
	wantOutcome(t, st.deliver(cl, req, cut), OutcomeTyped, TypedCheckFailed)
	wantBytes(t, st.written(), paste("one\ntwo"), "a cut delivery")

	wantOutcome(t, st.deliver(cl, st.req("next"), noCheck(t)), OutcomeTyped, TypedBesideText)
	wantBytes(t, st.written(), paste("next"), "beside the leftover")
}

// The PTY refuses the paste only once it is closed: the delivery stops with no
// Return, a later one on that run types nothing either, and the run after it
// starts with an empty composer.
func TestAgyComposerPartialWriteNoSubmit(t *testing.T) {
	st := newStub(t, Options{}, "agy", rawEchoAgent)
	cl := st.hub()
	st.sess.wmu.Lock()
	err := st.sess.ptmx.Close()
	st.sess.wmu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	for _, text := range []string{"lost", "after"} {
		out := st.deliver(cl, st.req(text), noCheck(t))
		if out.Outcome != OutcomeNoSession || out.Reason != "" {
			t.Fatalf("%s: delivered = %+v, want a bare no_session", text, out)
		}
	}
	if got := st.pauses.all(); len(got) != 0 {
		t.Fatalf("a failed paste paused before a Return: %v", got)
	}

	next := st.relaunch("agy")
	wantOutcome(t, next.deliver(cl, next.req("fresh"), nil), OutcomeSubmitted, "")
	wantBytes(t, next.written(), cat(paste("fresh"), []byte("\r")), "the next run")
}

// 0x7f takes exactly one character, so a fully erased draft frees the prompt.
func TestAgyComposerBackspaceFreesPrompt(t *testing.T) {
	st := newStub(t, Options{}, "agy", rawEchoAgent)
	cl := st.hub()
	st.desktop.typeChunks([]byte("ab"), []byte{0x7f})
	st.written()
	held := st.req("held")
	held.HoldIfPromptText = true
	wantOutcome(t, st.deliver(cl, held, noCheck(t)), OutcomeHeld, HeldPromptHasText)

	st.desktop.typeChunks([]byte{0x7f})
	st.written()
	wantOutcome(t, st.deliver(cl, held, nil), OutcomeSubmitted, "")
}
