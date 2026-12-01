package cmd

import (
	"context"
	"errors"
	"strings"
	"testing"

	"watchtower/internal/inboxtune"
	"watchtower/internal/llmusage"
)

func TestAIQueryPurpose_TagsContext(t *testing.T) {
	for _, purpose := range []string{"spec_review.discuss", "review.reviewer", "ask.explain"} {
		ctx, err := queryContext(context.Background(), purpose)
		if err != nil {
			t.Fatalf("queryContext(%s): %v", purpose, err)
		}
		got, ok := llmusage.PurposeFrom(ctx)
		if !ok || got != purpose {
			t.Fatalf("PurposeFrom = %q, %v; want %s, true", got, ok, purpose)
		}
	}
}

func TestAIQueryPurpose_EmptyLeavesContextUntagged(t *testing.T) {
	ctx, err := queryContext(context.Background(), "")
	if err != nil {
		t.Fatalf("queryContext: %v", err)
	}
	if got, ok := llmusage.PurposeFrom(ctx); ok {
		t.Fatalf("PurposeFrom = %q; want no purpose without --purpose", got)
	}
}

func TestAIQueryPurpose_RefusesUnknown(t *testing.T) {
	_, err := queryContext(context.Background(), "digest.channel")
	if err == nil {
		t.Fatal("queryContext accepted an unknown purpose")
	}
	var ec *exitCodeError
	if !errors.As(err, &ec) || ec.code != 2 {
		t.Fatalf("err = %v; want an exit-2 usage error", err)
	}
	if !strings.Contains(err.Error(), "unknown --purpose") {
		t.Fatalf("err = %q; want it to say unknown --purpose", err)
	}
}

// The tuning chat's turns are their own Usage line (owner, ask #1132, spec
// 2026-11-03 D53); a near-miss purpose is still a usage error.
func TestQueryContext_TuningChatPurpose(t *testing.T) {
	ctx, err := queryContext(context.Background(), "tuning.chat")
	if err != nil {
		t.Fatalf("queryContext(tuning.chat): %v", err)
	}
	if got, ok := llmusage.PurposeFrom(ctx); !ok || got != "tuning.chat" {
		t.Fatalf("PurposeFrom = %q, %v; want tuning.chat, true", got, ok)
	}
	_, err = queryContext(context.Background(), "tuning.replay")
	var ec *exitCodeError
	if !errors.As(err, &ec) || ec.code != 2 {
		t.Fatalf("tuning.replay: err = %v; want an exit-2 usage error", err)
	}
}

// The inbox Tune chat's turns are their own Usage line (spec 2026-11-28 §4).
func TestQueryContext_InboxTuneChatPurpose(t *testing.T) {
	ctx, err := queryContext(context.Background(), inboxtune.ChatPurpose)
	if err != nil {
		t.Fatalf("queryContext(%s): %v", inboxtune.ChatPurpose, err)
	}
	if got, ok := llmusage.PurposeFrom(ctx); !ok || got != "inbox_tune.chat" {
		t.Fatalf("PurposeFrom = %q, %v; want inbox_tune.chat, true", got, ok)
	}
}
