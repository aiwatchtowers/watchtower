package dbkey

// The Keychain query and attribute dictionaries, as data. They are built here
// in pure Go so every platform's tests can assert their shape (data protection
// keychain, no prompt, no sync, no file-keychain fallback); the darwin backend
// turns them into CFDictionaries through one lookup table of Security
// constant names (keychain_darwin.go).

// attr is one dictionary entry. Key is a Security constant's name, such as
// "kSecAttrAccessGroup". Value is one of: bool, int, string (a CFString),
// []byte (a CFData), secConst (another Security constant), accessControl, or
// []attr (a nested dictionary).
type attr struct {
	Key   string
	Value any
}

// secConst is a value that is itself a Security constant, named.
type secConst string

// accessControl is a SecAccessControlCreateWithFlags value.
type accessControl struct {
	Protection      secConst
	PrivateKeyUsage bool
}

const (
	accessibleAfterFirstUnlock = secConst("kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly")
	authUIFail                 = secConst("kSecUseAuthenticationUIFail")
)

// noPrompt is on every dictionary: the data protection keychain only (never
// the file-based login keychain) and no authentication UI, so a call fails
// with a status instead of showing a dialog.
func noPrompt() []attr {
	return []attr{
		{"kSecUseDataProtectionKeychain", true},
		{"kSecUseAuthenticationUI", authUIFail},
	}
}

// seKeyCreateAttrs is SecKeyCreateRandomKey's dictionary: a permanent P-256
// Secure Enclave key, usable after the first unlock with no user presence.
func seKeyCreateAttrs(group, tag string) []attr {
	return []attr{
		{"kSecAttrKeyType", secConst("kSecAttrKeyTypeECSECPrimeRandom")},
		{"kSecAttrKeySizeInBits", 256},
		{"kSecAttrTokenID", secConst("kSecAttrTokenIDSecureEnclave")},
		{"kSecUseDataProtectionKeychain", true},
		{"kSecPrivateKeyAttrs", []attr{
			{"kSecAttrIsPermanent", true},
			{"kSecAttrApplicationTag", []byte(tag)},
			{"kSecAttrAccessGroup", group},
			{"kSecAttrAccessControl", accessControl{Protection: accessibleAfterFirstUnlock, PrivateKeyUsage: true}},
		}},
	}
}

// seKeyQueryAttrs matches the Secure Enclave private key by its tag, for
// SecItemDelete as is and, through fetchOne, for its reference.
func seKeyQueryAttrs(group, tag string) []attr {
	return append([]attr{
		{"kSecClass", secConst("kSecClassKey")},
		{"kSecAttrKeyType", secConst("kSecAttrKeyTypeECSECPrimeRandom")},
		{"kSecAttrKeyClass", secConst("kSecAttrKeyClassPrivate")},
		{"kSecAttrApplicationTag", []byte(tag)},
		{"kSecAttrAccessGroup", group},
	}, noPrompt()...)
}

// wrappedAddAttrs is SecItemAdd's dictionary for the wrapped key; the C layer
// adds kSecValueData.
func wrappedAddAttrs(group, account string) []attr {
	return append(wrappedQueryAttrs(group, account),
		attr{"kSecAttrAccessible", accessibleAfterFirstUnlock})
}

// wrappedQueryAttrs matches one wrapped key, for SecItemDelete as is and,
// through fetchOne, for its data.
func wrappedQueryAttrs(group, account string) []attr {
	return append([]attr{
		{"kSecClass", secConst("kSecClassGenericPassword")},
		{"kSecAttrService", Service},
		{"kSecAttrAccount", account},
		{"kSecAttrAccessGroup", group},
		{"kSecAttrSynchronizable", false},
	}, noPrompt()...)
}

// wrappedListAttrs matches every wrapped key in the group and returns their
// attributes, never their data.
func wrappedListAttrs(group string) []attr {
	return append([]attr{
		{"kSecClass", secConst("kSecClassGenericPassword")},
		{"kSecAttrService", Service},
		{"kSecAttrAccessGroup", group},
		{"kSecAttrSynchronizable", false},
		{"kSecReturnAttributes", true},
		{"kSecMatchLimit", secConst("kSecMatchLimitAll")},
	}, noPrompt()...)
}

// fetchOne is query plus ret (kSecReturnData or kSecReturnRef) for a single
// match. It never modifies query.
func fetchOne(query []attr, ret string) []attr {
	out := make([]attr, 0, len(query)+2)
	out = append(out, query...)
	return append(out,
		attr{ret, true},
		attr{"kSecMatchLimit", secConst("kSecMatchLimitOne")})
}

// constName is v's Security constant name when v is a secConst or an
// accessControl, else "".
func constName(v any) string {
	switch v := v.(type) {
	case secConst:
		return string(v)
	case accessControl:
		return string(v.Protection)
	}
	return ""
}
