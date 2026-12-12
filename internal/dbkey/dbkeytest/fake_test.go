package dbkeytest_test

import (
	"bytes"
	"errors"
	"testing"

	"watchtower/internal/dbkey"
	"watchtower/internal/dbkey/dbkeytest"
)

const group = "test.group"

func TestFakeKeychain_WrapNeedsItsOwnSEKey(t *testing.T) {
	f := dbkeytest.NewFakeKeychain(group)
	tagA := dbkey.SETagPrefix + "a"
	tagB := dbkey.SETagPrefix + "b"
	for _, tag := range []string{tagA, tagB} {
		if err := f.CreateSEKey(group, tag); err != nil {
			t.Fatalf("CreateSEKey %s: %v", tag, err)
		}
	}
	plain := bytes.Repeat([]byte{7}, dbkey.KeyLen)
	blob, err := f.Wrap(group, tagA, plain)
	if err != nil {
		t.Fatalf("Wrap: %v", err)
	}
	if bytes.Contains(blob, plain) {
		t.Fatal("the blob carries the plain key as is")
	}

	got, err := f.Unwrap(group, tagA, blob)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("Unwrap under its own tag = %x, %v; want the plain key", got, err)
	}
	if _, err := f.Unwrap(group, tagB, blob); !errors.Is(err, dbkey.ErrUnwrapRejected) {
		t.Fatalf("Unwrap under another tag = %v, want ErrUnwrapRejected", err)
	}

	f.Wipe()
	if _, err := f.Unwrap(group, tagA, blob); !errors.Is(err, dbkey.ErrKeyMissing) {
		t.Fatalf("Unwrap after Wipe = %v, want ErrKeyMissing", err)
	}
	// A new SE key under the same tag is a different key (a new Mac).
	if err := f.CreateSEKey(group, tagA); err != nil {
		t.Fatalf("CreateSEKey after Wipe: %v", err)
	}
	if _, err := f.Unwrap(group, tagA, blob); !errors.Is(err, dbkey.ErrUnwrapRejected) {
		t.Fatalf("Unwrap with a recreated SE key = %v, want ErrUnwrapRejected", err)
	}
}

func TestFakeKeychain_ItemsAndFailures(t *testing.T) {
	f := dbkeytest.NewFakeKeychain(group)
	if g, err := f.AccessGroup(); err != nil || g != group {
		t.Fatalf("AccessGroup = %q, %v", g, err)
	}
	if _, err := f.GetWrapped(group, "id"); !errors.Is(err, dbkey.ErrKeyMissing) {
		t.Fatalf("GetWrapped of a missing item = %v, want ErrKeyMissing", err)
	}
	if err := f.AddWrapped(group, "id", []byte("blob")); err != nil {
		t.Fatal(err)
	}
	if err := f.AddWrapped(group, "id", []byte("blob")); !errors.Is(err, dbkey.ErrKeychain) {
		t.Fatalf("a duplicate AddWrapped = %v, want an OSStatusError", err)
	}
	if ids, err := f.ListWrapped(group); err != nil || len(ids) != 1 || ids[0] != "id" {
		t.Fatalf("ListWrapped = %v, %v", ids, err)
	}

	f.FailNext("GetWrapped", dbkey.ErrLocked)
	if _, err := f.GetWrapped(group, "id"); !errors.Is(err, dbkey.ErrLocked) {
		t.Fatalf("FailNext: %v", err)
	}
	if _, err := f.GetWrapped(group, "id"); err != nil {
		t.Fatalf("FailNext fails once only: %v", err)
	}
	f.Fail("DeleteWrapped", dbkey.ErrLocked)
	for range 2 {
		if err := f.DeleteWrapped(group, "id"); !errors.Is(err, dbkey.ErrLocked) {
			t.Fatalf("Fail: %v", err)
		}
	}

	want := []string{"AccessGroup", "GetWrapped:id", "AddWrapped:id", "AddWrapped:id", "ListWrapped",
		"GetWrapped:id", "GetWrapped:id", "DeleteWrapped:id", "DeleteWrapped:id"}
	got := f.Calls()
	if len(got) != len(want) {
		t.Fatalf("Calls = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Calls = %v, want %v", got, want)
		}
	}
}

func TestNoEntitlement(t *testing.T) {
	kc := dbkeytest.NoEntitlement()
	if _, err := kc.AccessGroup(); !errors.Is(err, dbkey.ErrNoEntitlement) {
		t.Fatalf("AccessGroup = %v, want ErrNoEntitlement", err)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("GetWrapped on NoEntitlement: want a panic")
		}
	}()
	_, _ = kc.GetWrapped(group, "id")
}
