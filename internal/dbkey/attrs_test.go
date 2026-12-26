package dbkey

import (
	"strings"
	"testing"
)

const (
	testGroup   = "TEAM.example.group"
	testAccount = "0123456789abcdef0123456789abcdef"
)

func testTag() string { return SETagPrefix + testAccount }

// find returns the value of key in attrs (top level only).
func find(attrs []attr, key string) (any, bool) {
	for _, a := range attrs {
		if a.Key == key {
			return a.Value, true
		}
	}
	return nil, false
}

// walk visits every attribute, nested dictionaries included.
func walk(attrs []attr, visit func(attr)) {
	for _, a := range attrs {
		visit(a)
		if nested, ok := a.Value.([]attr); ok {
			walk(nested, visit)
		}
	}
}

func want(t *testing.T, name string, attrs []attr, key string, value any) {
	t.Helper()
	got, ok := find(attrs, key)
	if !ok {
		t.Errorf("%s: no %s", name, key)
		return
	}
	if !attrValueEqual(got, value) {
		t.Errorf("%s: %s = %#v, want %#v", name, key, got, value)
	}
}

func attrValueEqual(a, b any) bool {
	if ab, ok := a.([]byte); ok {
		bb, ok := b.([]byte)
		return ok && string(ab) == string(bb)
	}
	return a == b
}

func TestAttrs_DataProtectionNoPromptNoSync(t *testing.T) {
	afterFirstUnlock := secConst("kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly")
	uiFail := secConst("kSecUseAuthenticationUIFail")

	builders := map[string][]attr{
		"seKeyCreateAttrs":  seKeyCreateAttrs(testGroup, testTag()),
		"seKeyQueryAttrs":   seKeyQueryAttrs(testGroup, testTag()),
		"wrappedAddAttrs":   wrappedAddAttrs(testGroup, testAccount),
		"wrappedQueryAttrs": wrappedQueryAttrs(testGroup, testAccount),
		"wrappedListAttrs":  wrappedListAttrs(testGroup),
	}
	queries := []string{"seKeyQueryAttrs", "wrappedAddAttrs", "wrappedQueryAttrs", "wrappedListAttrs"}

	for name, attrs := range builders {
		// The data protection keychain, always: there is no file-keychain path.
		want(t, name, attrs, "kSecUseDataProtectionKeychain", true)

		// The access group, at the top level or in the private-key attributes.
		var groupSeen bool
		walk(attrs, func(a attr) {
			if a.Key == "kSecAttrAccessGroup" && a.Value == testGroup {
				groupSeen = true
			}
		})
		if !groupSeen {
			t.Errorf("%s: no kSecAttrAccessGroup = %q", name, testGroup)
		}

		// No legacy ACL, no keychain reference, no always-accessible class.
		walk(attrs, func(a attr) {
			for _, s := range []string{a.Key, constName(a.Value)} {
				switch {
				case s == "kSecAttrAccess",
					strings.HasPrefix(s, "kSecAttrAccessibleAlways"),
					s == "kSecUseKeychain",
					s == "kSecMatchSearchList":
					t.Errorf("%s: names %s", name, s)
				}
			}
		})
	}

	for _, name := range queries {
		want(t, name, builders[name], "kSecUseAuthenticationUI", uiFail)
	}

	// The two things that are created carry AfterFirstUnlockThisDeviceOnly.
	ac, ok := find(builders["seKeyCreateAttrs"], "kSecPrivateKeyAttrs")
	if !ok {
		t.Fatal("seKeyCreateAttrs: no kSecPrivateKeyAttrs")
	}
	want(t, "seKeyCreateAttrs/private", ac.([]attr), "kSecAttrAccessControl",
		accessControl{Protection: afterFirstUnlock, PrivateKeyUsage: true})
	want(t, "wrappedAddAttrs", builders["wrappedAddAttrs"], "kSecAttrAccessible", afterFirstUnlock)

	// The wrapped item never syncs, and every wrapped query says so too.
	for _, name := range []string{"wrappedAddAttrs", "wrappedQueryAttrs", "wrappedListAttrs"} {
		want(t, name, builders[name], "kSecAttrSynchronizable", false)
	}

	// Listing reads attributes only, never the data.
	list := builders["wrappedListAttrs"]
	want(t, "wrappedListAttrs", list, "kSecMatchLimit", secConst("kSecMatchLimitAll"))
	want(t, "wrappedListAttrs", list, "kSecReturnAttributes", true)
	if _, ok := find(list, "kSecReturnData"); ok {
		t.Error("wrappedListAttrs asks for kSecReturnData")
	}
	if _, ok := find(list, "kSecAttrAccount"); ok {
		t.Error("wrappedListAttrs filters on an account")
	}
}

func TestAttrs_SEKeyShape(t *testing.T) {
	create := seKeyCreateAttrs(testGroup, testTag())
	want(t, "create", create, "kSecAttrKeyType", secConst("kSecAttrKeyTypeECSECPrimeRandom"))
	want(t, "create", create, "kSecAttrKeySizeInBits", 256)
	want(t, "create", create, "kSecAttrTokenID", secConst("kSecAttrTokenIDSecureEnclave"))
	priv, _ := find(create, "kSecPrivateKeyAttrs")
	want(t, "create/private", priv.([]attr), "kSecAttrIsPermanent", true)
	want(t, "create/private", priv.([]attr), "kSecAttrApplicationTag", []byte(testTag()))
	want(t, "create/private", priv.([]attr), "kSecAttrAccessGroup", testGroup)

	query := seKeyQueryAttrs(testGroup, testTag())
	want(t, "query", query, "kSecClass", secConst("kSecClassKey"))
	want(t, "query", query, "kSecAttrKeyClass", secConst("kSecAttrKeyClassPrivate"))
	want(t, "query", query, "kSecAttrApplicationTag", []byte(testTag()))
	want(t, "query", query, "kSecAttrAccessGroup", testGroup)

	item := wrappedQueryAttrs(testGroup, testAccount)
	want(t, "item", item, "kSecClass", secConst("kSecClassGenericPassword"))
	want(t, "item", item, "kSecAttrService", Service)
	want(t, "item", item, "kSecAttrAccount", testAccount)
	if _, ok := find(item, "kSecReturnData"); ok {
		t.Error("wrappedQueryAttrs asks for data: it also serves SecItemDelete")
	}

	fetch := fetchOne(item, "kSecReturnData")
	want(t, "fetch", fetch, "kSecReturnData", true)
	want(t, "fetch", fetch, "kSecMatchLimit", secConst("kSecMatchLimitOne"))
	if len(item) != len(fetch)-2 {
		t.Errorf("fetchOne changed its input: %d attrs, then %d", len(item), len(fetch))
	}
}
