package digest

import (
	"context"
	"errors"
	"testing"
	"time"

	"watchtower/internal/providers"
)

func TestQuotaCauseSurvivesTimeoutDecorator(t *testing.T) {
	typed := &providers.Failure{Provider: "claude", Category: providers.Quota, Scope: "installation", Cause: errors.New("diagnostic")}
	_, _, _, err := WithCallTimeout(errGenerator{typed}, time.Second).Generate(context.Background(), "", "", "")
	var failure *providers.Failure
	if !errors.As(err, &failure) || failure != typed {
		t.Fatalf("lost typed cause: %v", err)
	}
	if errors.Is(err, ErrAICall) {
		t.Fatal("quota became a transport failure")
	}
	// The deadline wrapper must preserve every original cause, including an
	// error produced by a CLI while cancellation was reaching the child.
	wrapped := (&timeoutGenerator{timeout: time.Second}).deadlineError(typed)
	if !errors.As(wrapped, &failure) || failure.Category != providers.Timeout || !errors.Is(wrapped, typed) || !errors.Is(wrapped, ErrAICall) || !errors.Is(wrapped, context.DeadlineExceeded) {
		t.Fatalf("deadline lost causes: %v", wrapped)
	}
}

func TestImageCapabilityRefusalStaysTyped(t *testing.T) {
	wrapped := WithCallTimeout(errGenerator{errors.New("not called")}, time.Second)
	if _, ok := ImageCapable(wrapped); ok {
		t.Fatal("text leaf acquired image capability")
	}
	_, _, err := wrapped.(ImageGenerator).GenerateWithImage(context.Background(), "", "", "missing.png", "image/png")
	var failure *providers.Failure
	if !errors.As(err, &failure) || failure.Category != providers.Capability {
		t.Fatalf("untyped image refusal: %v", err)
	}
}
