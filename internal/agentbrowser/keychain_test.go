package agentbrowser

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestSecurityKeychainReadsPassword(t *testing.T) {
	var gotName string
	var gotArgs []string
	kc := securityKeychain{run: func(_ context.Context, name string, args ...string) ([]byte, int, error) {
		gotName, gotArgs = name, args
		return []byte("pw-value\n"), 0, nil
	}}
	pw, err := kc.ChromePassword(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if pw != "pw-value" {
		t.Fatalf("password = %q", pw)
	}
	want := []string{"find-generic-password", "-w", "-s", "Chrome Safe Storage"}
	if gotName != securityPath || !slices.Equal(gotArgs, want) {
		t.Fatalf("ran %s %v", gotName, gotArgs)
	}
}

func TestSecurityKeychainNonZeroExitIsRefused(t *testing.T) {
	for _, code := range []int{128, 51, 36} {
		kc := securityKeychain{run: func(context.Context, string, ...string) ([]byte, int, error) {
			return nil, code, nil
		}}
		_, err := kc.ChromePassword(context.Background())
		if !errors.Is(err, ErrKeychainRefused) {
			t.Fatalf("exit %d: err = %v, want ErrKeychainRefused", code, err)
		}
	}
}

func TestSecurityKeychainStartFailureIsNotRefused(t *testing.T) {
	boom := errors.New("no such file")
	kc := securityKeychain{run: func(context.Context, string, ...string) ([]byte, int, error) {
		return nil, -1, boom
	}}
	_, err := kc.ChromePassword(context.Background())
	if !errors.Is(err, boom) || errors.Is(err, ErrKeychainRefused) {
		t.Fatalf("err = %v", err)
	}
}

func TestSecurityKeychainEmptyPasswordFails(t *testing.T) {
	kc := securityKeychain{run: func(context.Context, string, ...string) ([]byte, int, error) {
		return []byte("\n"), 0, nil
	}}
	if _, err := kc.ChromePassword(context.Background()); err == nil {
		t.Fatal("empty password accepted")
	}
}

func TestRunCommandReportsExitCode(t *testing.T) {
	out, code, err := runCommand(context.Background(), "/bin/sh", "-c", "printf hi; exit 51")
	if err != nil {
		t.Fatal(err)
	}
	if code != 51 || string(out) != "hi" {
		t.Fatalf("out = %q, code = %d", out, code)
	}
	if _, _, err := runCommand(context.Background(), "/nonexistent/binary"); err == nil {
		t.Fatal("start of a missing binary succeeded")
	}
}

func TestSecurityKeychainItemMissing(t *testing.T) {
	kc := securityKeychain{run: func(context.Context, string, ...string) ([]byte, int, error) {
		return nil, 44, nil // errSecItemNotFound: Chrome never stored its key
	}}
	_, err := kc.ChromePassword(context.Background())
	if !errors.Is(err, ErrChromeKeyMissing) || errors.Is(err, ErrKeychainRefused) {
		t.Fatalf("err = %v, want ErrChromeKeyMissing only", err)
	}
}
