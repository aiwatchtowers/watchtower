//go:build darwin

package dbkey

/*
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <stdlib.h>
#include <string.h>
#include <Security/Security.h>

// The one table that turns a Security constant's name (attrs.go) into the
// constant. A name missing here is a test failure (TestAttrs_EveryNameKnownToC).
typedef struct {
	const char *name;
	const CFStringRef *value;
} wt_dbkey_const;

static const wt_dbkey_const wt_dbkey_consts[] = {
	{"kSecClass", &kSecClass},
	{"kSecClassGenericPassword", &kSecClassGenericPassword},
	{"kSecClassKey", &kSecClassKey},
	{"kSecAttrService", &kSecAttrService},
	{"kSecAttrAccount", &kSecAttrAccount},
	{"kSecAttrAccessGroup", &kSecAttrAccessGroup},
	{"kSecAttrAccessible", &kSecAttrAccessible},
	{"kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly", &kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly},
	{"kSecAttrAccessControl", &kSecAttrAccessControl},
	{"kSecAttrSynchronizable", &kSecAttrSynchronizable},
	{"kSecAttrKeyType", &kSecAttrKeyType},
	{"kSecAttrKeyTypeECSECPrimeRandom", &kSecAttrKeyTypeECSECPrimeRandom},
	{"kSecAttrKeySizeInBits", &kSecAttrKeySizeInBits},
	{"kSecAttrKeyClass", &kSecAttrKeyClass},
	{"kSecAttrKeyClassPrivate", &kSecAttrKeyClassPrivate},
	{"kSecAttrTokenID", &kSecAttrTokenID},
	{"kSecAttrTokenIDSecureEnclave", &kSecAttrTokenIDSecureEnclave},
	{"kSecAttrIsPermanent", &kSecAttrIsPermanent},
	{"kSecAttrApplicationTag", &kSecAttrApplicationTag},
	{"kSecPrivateKeyAttrs", &kSecPrivateKeyAttrs},
	{"kSecUseDataProtectionKeychain", &kSecUseDataProtectionKeychain},
// Deprecated since macOS 11 with no replacement for "fail, never prompt"
// (LAContext.interactionNotAllowed needs LocalAuthentication); the gate
// verified these two.
#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
	{"kSecUseAuthenticationUI", &kSecUseAuthenticationUI},
	{"kSecUseAuthenticationUIFail", &kSecUseAuthenticationUIFail},
#pragma clang diagnostic pop
	{"kSecReturnData", &kSecReturnData},
	{"kSecReturnRef", &kSecReturnRef},
	{"kSecReturnAttributes", &kSecReturnAttributes},
	{"kSecMatchLimit", &kSecMatchLimit},
	{"kSecMatchLimitOne", &kSecMatchLimitOne},
	{"kSecMatchLimitAll", &kSecMatchLimitAll},
};

static CFTypeRef wt_dbkey_lookup(const char *name) {
	for (size_t i = 0; i < sizeof(wt_dbkey_consts) / sizeof(wt_dbkey_consts[0]); i++) {
		if (strcmp(wt_dbkey_consts[i].name, name) == 0) {
			return (CFTypeRef)*wt_dbkey_consts[i].value;
		}
	}
	return NULL;
}

// Values. Each returns a +1 reference the caller releases.
static CFTypeRef wt_dbkey_dict(void) {
	return CFDictionaryCreateMutable(NULL, 0,
		&kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
}
static void wt_dbkey_set(CFTypeRef d, CFTypeRef k, CFTypeRef v) {
	CFDictionarySetValue((CFMutableDictionaryRef)d, k, v);
}
static CFTypeRef wt_dbkey_string(const char *s) {
	return CFStringCreateWithCString(NULL, s, kCFStringEncodingUTF8);
}
static CFTypeRef wt_dbkey_data(const void *p, int n) {
	return CFDataCreate(NULL, p, n);
}
static CFTypeRef wt_dbkey_int(int v) {
	return CFNumberCreate(NULL, kCFNumberIntType, &v);
}
static CFTypeRef wt_dbkey_bool(int v) {
	return CFRetain(v ? kCFBooleanTrue : kCFBooleanFalse);
}
static CFTypeRef wt_dbkey_retain(CFTypeRef v) {
	return CFRetain(v);
}

// wt_dbkey_code returns err's code (an OSStatus for Security's errors) and
// releases it.
static CFIndex wt_dbkey_code(CFErrorRef err) {
	if (err == NULL) {
		return errSecInternalError;
	}
	CFIndex code = CFErrorGetCode(err);
	CFRelease(err);
	return code;
}

static CFTypeRef wt_dbkey_access_control(CFTypeRef protection, int privateKeyUsage, CFIndex *code) {
	CFErrorRef err = NULL;
	SecAccessControlRef ac = SecAccessControlCreateWithFlags(NULL, protection,
		privateKeyUsage ? kSecAccessControlPrivateKeyUsage : 0, &err);
	if (ac == NULL) {
		*code = wt_dbkey_code(err);
	}
	return ac;
}

// The Security entry points. Go counts every call (secCalls).
static OSStatus wt_dbkey_copy_matching(CFTypeRef q, CFTypeRef *out) {
	*out = NULL;
	return SecItemCopyMatching((CFDictionaryRef)q, out);
}

// wt_dbkey_add adds the item with data as its kSecValueData.
static OSStatus wt_dbkey_add(CFTypeRef q, const void *data, int n) {
	CFDataRef d = CFDataCreate(NULL, data, n);
	CFDictionarySetValue((CFMutableDictionaryRef)q, kSecValueData, d);
	OSStatus st = SecItemAdd((CFDictionaryRef)q, NULL);
	CFDictionaryRemoveValue((CFMutableDictionaryRef)q, kSecValueData);
	CFRelease(d);
	return st;
}

static OSStatus wt_dbkey_delete(CFTypeRef q) {
	return SecItemDelete((CFDictionaryRef)q);
}

static SecKeyRef wt_dbkey_create_random(CFTypeRef attrs, CFIndex *code) {
	CFErrorRef err = NULL;
	SecKeyRef key = SecKeyCreateRandomKey((CFDictionaryRef)attrs, &err);
	if (key == NULL) {
		*code = wt_dbkey_code(err);
	}
	return key;
}

// wt_dbkey_copy_key finds one key reference.
static SecKeyRef wt_dbkey_copy_key(CFTypeRef q, OSStatus *st) {
	CFTypeRef out = NULL;
	*st = SecItemCopyMatching((CFDictionaryRef)q, &out);
	if (*st != errSecSuccess) {
		return NULL;
	}
	if (out == NULL || CFGetTypeID(out) != SecKeyGetTypeID()) {
		if (out != NULL) CFRelease(out);
		*st = errSecDecode;
		return NULL;
	}
	return (SecKeyRef)out;
}

static void wt_dbkey_release_key(SecKeyRef k) {
	if (k != NULL) CFRelease(k);
}

#define WT_DBKEY_ALG kSecKeyAlgorithmECIESEncryptionCofactorVariableIVX963SHA256AESGCM

// wt_dbkey_encrypt wraps plain under priv's public key. plain is copied into
// a buffer this function zeroes and frees, so no unzeroed copy of the key is
// left in CoreFoundation's heap.
static CFDataRef wt_dbkey_encrypt(SecKeyRef priv, const void *plain, int n, CFIndex *code) {
	SecKeyRef pub = SecKeyCopyPublicKey(priv);
	if (pub == NULL) {
		*code = errSecInvalidKeyRef;
		return NULL;
	}
	void *buf = malloc((size_t)n);
	if (buf == NULL) {
		CFRelease(pub);
		*code = errSecAllocate;
		return NULL;
	}
	memcpy(buf, plain, (size_t)n);
	CFDataRef in = CFDataCreateWithBytesNoCopy(NULL, buf, n, kCFAllocatorNull);
	CFErrorRef err = NULL;
	CFDataRef out = SecKeyCreateEncryptedData(pub, WT_DBKEY_ALG, in, &err);
	CFRelease(pub);
	// Free buf only if nothing kept the CFData that points at it. The retain
	// count is advisory API; if Security ever kept the CFData, buf is leaked
	// (not zeroed) rather than freed under it — a use-after-free is worse.
	int sole = CFGetRetainCount(in) == 1;
	CFRelease(in);
	if (sole) {
		memset_s(buf, (size_t)n, 0, (size_t)n);
		free(buf);
	}
	if (out == NULL) {
		*code = wt_dbkey_code(err);
	}
	return out;
}

// wt_dbkey_decrypt unwraps blob with priv. The CFData it returns is
// immutable and cannot be zeroed: the Go caller copies it, releases it and
// clears its own copy.
// On failure *domain says where *code comes from: WT_DBKEY_NO_ERROR (no
// CFError at all), WT_DBKEY_OSSTATUS (kCFErrorDomainOSStatus) or
// WT_DBKEY_OTHER_DOMAIN.
enum { WT_DBKEY_NO_ERROR = 0, WT_DBKEY_OSSTATUS = 1, WT_DBKEY_OTHER_DOMAIN = 2 };
static CFDataRef wt_dbkey_decrypt(SecKeyRef priv, const void *blob, int n, CFIndex *code, int *domain) {
	CFDataRef in = CFDataCreate(NULL, blob, n);
	CFErrorRef err = NULL;
	CFDataRef out = SecKeyCreateDecryptedData(priv, WT_DBKEY_ALG, in, &err);
	CFRelease(in);
	if (out == NULL) {
		if (err == NULL) {
			*domain = WT_DBKEY_NO_ERROR;
		} else if (CFEqual(CFErrorGetDomain(err), kCFErrorDomainOSStatus)) {
			*domain = WT_DBKEY_OSSTATUS;
		} else {
			*domain = WT_DBKEY_OTHER_DOMAIN;
		}
		*code = wt_dbkey_code(err);
	}
	return out;
}

// wt_dbkey_import_x963 makes an in-memory P-256 private key (04 || X || Y ||
// D), for the ECIES fixture. It never touches the Keychain.
static SecKeyRef wt_dbkey_import_x963(const void *p, int n, CFIndex *code) {
	CFMutableDictionaryRef a = CFDictionaryCreateMutable(NULL, 0,
		&kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	int bits = 256;
	CFNumberRef nb = CFNumberCreate(NULL, kCFNumberIntType, &bits);
	CFDictionarySetValue(a, kSecAttrKeyType, kSecAttrKeyTypeECSECPrimeRandom);
	CFDictionarySetValue(a, kSecAttrKeyClass, kSecAttrKeyClassPrivate);
	CFDictionarySetValue(a, kSecAttrKeySizeInBits, nb);
	CFRelease(nb);
	CFDataRef d = CFDataCreate(NULL, p, n);
	CFErrorRef err = NULL;
	SecKeyRef key = SecKeyCreateWithData(d, a, &err);
	CFRelease(d);
	CFRelease(a);
	if (key == NULL) {
		*code = wt_dbkey_code(err);
	}
	return key;
}

static int wt_dbkey_is_data(CFTypeRef v) {
	return v != NULL && CFGetTypeID(v) == CFDataGetTypeID();
}

// wt_dbkey_count is the length of a kSecMatchLimitAll result, or -1 when it
// is not an array.
static CFIndex wt_dbkey_count(CFTypeRef v) {
	if (v == NULL || CFGetTypeID(v) != CFArrayGetTypeID()) {
		return -1;
	}
	return CFArrayGetCount((CFArrayRef)v);
}

// wt_dbkey_account_at copies the i-th dictionary's kSecAttrAccount into buf;
// 0 on success, -1 when it has none or it does not fit.
static int wt_dbkey_account_at(CFTypeRef arr, CFIndex i, char *buf, int cap) {
	CFTypeRef item = CFArrayGetValueAtIndex((CFArrayRef)arr, i);
	if (item == NULL || CFGetTypeID(item) != CFDictionaryGetTypeID()) {
		return -1;
	}
	CFTypeRef acct = CFDictionaryGetValue((CFDictionaryRef)item, kSecAttrAccount);
	if (acct == NULL || CFGetTypeID(acct) != CFStringGetTypeID()) {
		return -1;
	}
	return CFStringGetCString((CFStringRef)acct, buf, cap, kCFStringEncodingUTF8) ? 0 : -1;
}

// wt_dbkey_app_identifier reads this process's application identifier from
// its code-signing entitlements, without any SecItem call. 0: buf holds it;
// 1: no (usable) application identifier; 2: keychain-access-groups exists
// and does not list it.
static int wt_dbkey_app_identifier(char *buf, int cap) {
	SecTaskRef task = SecTaskCreateFromSelf(NULL);
	if (task == NULL) {
		return 1;
	}
	CFTypeRef app = SecTaskCopyValueForEntitlement(task, CFSTR("com.apple.application-identifier"), NULL);
	CFTypeRef groups = SecTaskCopyValueForEntitlement(task, CFSTR("keychain-access-groups"), NULL);
	CFRelease(task);
	int rc = 1;
	if (app != NULL && CFGetTypeID(app) == CFStringGetTypeID() &&
		CFStringGetLength((CFStringRef)app) > 0 &&
		CFStringGetCString((CFStringRef)app, buf, cap, kCFStringEncodingUTF8)) {
		rc = 0;
		if (groups != NULL) {
			rc = 2;
			if (CFGetTypeID(groups) == CFArrayGetTypeID() &&
				CFArrayContainsValue((CFArrayRef)groups,
					CFRangeMake(0, CFArrayGetCount((CFArrayRef)groups)), app)) {
				rc = 0;
			}
		}
	}
	if (app != NULL) CFRelease(app);
	if (groups != NULL) CFRelease(groups);
	return rc;
}
*/
import "C"

import (
	"fmt"
	"sync"
	"sync/atomic"
	"unsafe"
)

// Security.framework statuses with a named meaning here.
const (
	errSecInteractionNotAllowed = -25308
	errSecItemNotFound          = -25300
	errSecMissingEntitlement    = -34018
)

// secCalls counts every call into a SecItem*/SecKey* entry point, made in
// the Go wrappers just before the C call (importPrivateKeyX963, which never
// reaches the Keychain, is not counted). Only tests read it, to prove a path
// reaches none.
var secCalls atomic.Int64

func secCall() { secCalls.Add(1) }

// systemKeychain is Keychain over Security.framework: the data protection
// keychain, one access group, never a prompt.
type systemKeychain struct{}

// SystemKeychain is the platform Keychain.
func SystemKeychain() Keychain { return systemKeychain{} }

// appGroup caches the entitlement read: it cannot change while the process
// runs.
var appGroup struct {
	once  sync.Once
	group string
	err   error
}

// AccessGroup answers from the code-signing entitlements alone, never from a
// SecItem call: the application identifier, which must also be listed in
// keychain-access-groups when that entitlement exists.
func (systemKeychain) AccessGroup() (string, error) {
	appGroup.once.Do(func() {
		buf := make([]byte, 1024)
		rc := C.wt_dbkey_app_identifier((*C.char)(unsafe.Pointer(&buf[0])), C.int(len(buf)))
		if rc != 0 {
			appGroup.err = ErrNoEntitlement
			return
		}
		appGroup.group = C.GoString((*C.char)(unsafe.Pointer(&buf[0])))
	})
	return appGroup.group, appGroup.err
}

func (systemKeychain) CreateSEKey(group, tag string) error {
	d, err := buildDict(seKeyCreateAttrs(group, tag))
	if err != nil {
		return err
	}
	defer C.CFRelease(d)
	var code C.CFIndex
	secCall()
	key := C.wt_dbkey_create_random(d, &code)
	if key == 0 {
		return statusErr("create SE key", int32(code))
	}
	C.wt_dbkey_release_key(key)
	return nil
}

func (systemKeychain) DeleteSEKey(group, tag string) error {
	return deleteItem("delete SE key", seKeyQueryAttrs(group, tag))
}

func (systemKeychain) Wrap(group, tag string, plain []byte) ([]byte, error) {
	key, err := copySEKey(group, tag)
	if err != nil {
		return nil, err
	}
	defer C.wt_dbkey_release_key(key)
	return wrapWithKey(key, plain)
}

func (systemKeychain) Unwrap(group, tag string, blob []byte) ([]byte, error) {
	key, err := copySEKey(group, tag)
	if err != nil {
		return nil, err
	}
	defer C.wt_dbkey_release_key(key)
	return unwrapWithKey(key, blob)
}

func (systemKeychain) AddWrapped(group, account string, blob []byte) error {
	if len(blob) == 0 {
		return fmt.Errorf("%w: refusing to store an empty wrapped key", ErrKeychain)
	}
	d, err := buildDict(wrappedAddAttrs(group, account))
	if err != nil {
		return err
	}
	defer C.CFRelease(d)
	secCall()
	st := C.wt_dbkey_add(d, unsafe.Pointer(&blob[0]), C.int(len(blob)))
	return statusErr("add wrapped key", int32(st))
}

func (systemKeychain) GetWrapped(group, account string) ([]byte, error) {
	d, err := buildDict(fetchOne(wrappedQueryAttrs(group, account), "kSecReturnData"))
	if err != nil {
		return nil, err
	}
	defer C.CFRelease(d)
	var out C.CFTypeRef
	secCall()
	if err := statusErr("read wrapped key", int32(C.wt_dbkey_copy_matching(d, &out))); err != nil {
		return nil, err
	}
	defer C.CFRelease(out)
	if C.wt_dbkey_is_data(out) == 0 {
		return nil, &OSStatusError{Op: "read wrapped key", Status: -26275} // errSecDecode
	}
	return cfBytes(C.CFDataRef(out)), nil
}

func (systemKeychain) DeleteWrapped(group, account string) error {
	return deleteItem("delete wrapped key", wrappedQueryAttrs(group, account))
}

func (systemKeychain) ListWrapped(group string) ([]string, error) {
	d, err := buildDict(wrappedListAttrs(group))
	if err != nil {
		return nil, err
	}
	defer C.CFRelease(d)
	var out C.CFTypeRef
	secCall()
	st := int32(C.wt_dbkey_copy_matching(d, &out))
	if st == errSecItemNotFound {
		return []string{}, nil
	}
	if err := statusErr("list wrapped keys", st); err != nil {
		return nil, err
	}
	defer C.CFRelease(out)
	n := int(C.wt_dbkey_count(out))
	if n < 0 {
		return nil, &OSStatusError{Op: "list wrapped keys", Status: -26275} // errSecDecode
	}
	ids := make([]string, 0, n)
	buf := make([]byte, 256)
	for i := range n {
		if C.wt_dbkey_account_at(out, C.CFIndex(i), (*C.char)(unsafe.Pointer(&buf[0])), C.int(len(buf))) != 0 {
			continue // not one of ours: an item with no readable account
		}
		ids = append(ids, C.GoString((*C.char)(unsafe.Pointer(&buf[0]))))
	}
	return ids, nil
}

// copySEKey finds the Secure Enclave key's reference; the caller releases it.
func copySEKey(group, tag string) (C.SecKeyRef, error) {
	d, err := buildDict(fetchOne(seKeyQueryAttrs(group, tag), "kSecReturnRef"))
	if err != nil {
		return 0, err
	}
	defer C.CFRelease(d)
	var st C.OSStatus
	secCall()
	key := C.wt_dbkey_copy_key(d, &st)
	if key == 0 {
		return 0, statusErr("find SE key", int32(st))
	}
	return key, nil
}

// wrapWithKey encrypts plain to priv's public key (ECIES, cofactor, variable
// IV, X9.63 SHA-256, AES-GCM). Wrap and the ECIES fixture both run it.
func wrapWithKey(priv C.SecKeyRef, plain []byte) ([]byte, error) {
	if len(plain) == 0 {
		return nil, fmt.Errorf("%w: refusing to wrap an empty key", ErrKeychain)
	}
	var code C.CFIndex
	secCall()
	out := C.wt_dbkey_encrypt(priv, unsafe.Pointer(&plain[0]), C.int(len(plain)), &code)
	if out == 0 {
		return nil, statusErr("wrap", int32(code))
	}
	defer C.CFRelease(C.CFTypeRef(out))
	return cfBytes(out), nil
}

// unwrapWithKey decrypts blob with priv. Unwrap and the ECIES fixture both
// run it. The caller owns (and clears) the returned key.
func unwrapWithKey(priv C.SecKeyRef, blob []byte) ([]byte, error) {
	if len(blob) == 0 {
		return nil, &OSStatusError{Op: "unwrap", Status: -26275} // errSecDecode
	}
	var code C.CFIndex
	var domain C.int
	secCall()
	out := C.wt_dbkey_decrypt(priv, unsafe.Pointer(&blob[0]), C.int(len(blob)), &code, &domain)
	if out == 0 {
		return nil, unwrapErr(unwrapDomain(domain), int32(code))
	}
	defer C.CFRelease(C.CFTypeRef(out))
	return cfBytes(out), nil
}

// unwrapDomain is the CFError domain of a failed decrypt (the C enum).
type unwrapDomain int

const (
	unwrapNoError     unwrapDomain = C.WT_DBKEY_NO_ERROR
	unwrapOSStatus    unwrapDomain = C.WT_DBKEY_OSSTATUS
	unwrapOtherDomain unwrapDomain = C.WT_DBKEY_OTHER_DOMAIN
)

// errSecParam is what SecKeyCreateDecryptedData reports, in the OSStatus
// domain, when the key was found and refused the blob (a wrong key, a
// flipped tag, a short blob).
const errSecParam = -50

// unwrapErr classifies a failed decrypt. Only (OSStatus domain, -50) is
// ErrUnwrapRejected, the one Unwrap failure the store reads as key loss.
// A missing CFError is ErrKeychain; a locked device or a missing
// entitlement keeps its own class; everything else is an *OSStatusError
// (Keychain trouble, retried), never key loss.
func unwrapErr(domain unwrapDomain, code int32) error {
	switch domain {
	case unwrapNoError:
		return fmt.Errorf("%w: unwrap failed with no error", ErrKeychain)
	case unwrapOSStatus:
		switch code {
		case errSecParam:
			return fmt.Errorf("%w: %w", ErrUnwrapRejected, &OSStatusError{Op: "unwrap", Status: code})
		case errSecInteractionNotAllowed, errSecMissingEntitlement:
			return statusErr("unwrap", code)
		}
	case unwrapOtherDomain:
	}
	return &OSStatusError{Op: "unwrap", Status: code}
}

// importPrivateKeyX963 makes an in-memory P-256 private key from its X9.63
// form, for the ECIES fixture; it never touches the Keychain. The caller
// releases it with releaseKey.
func importPrivateKeyX963(x963 []byte) (C.SecKeyRef, error) {
	if len(x963) == 0 {
		return 0, fmt.Errorf("%w: empty private key", ErrKeychain)
	}
	var code C.CFIndex
	key := C.wt_dbkey_import_x963(unsafe.Pointer(&x963[0]), C.int(len(x963)), &code)
	if key == 0 {
		return 0, statusErr("import key", int32(code))
	}
	return key, nil
}

func releaseKey(key C.SecKeyRef) { C.wt_dbkey_release_key(key) }

func deleteItem(op string, attrs []attr) error {
	d, err := buildDict(attrs)
	if err != nil {
		return err
	}
	defer C.CFRelease(d)
	secCall()
	return statusErr(op, int32(C.wt_dbkey_delete(d)))
}

// statusErr maps a Security status to the store's named errors.
func statusErr(op string, st int32) error {
	switch st {
	case 0:
		return nil
	case errSecInteractionNotAllowed:
		return fmt.Errorf("%w (%s)", ErrLocked, op)
	case errSecItemNotFound:
		return fmt.Errorf("%w (%s)", ErrKeyMissing, op)
	case errSecMissingEntitlement:
		// Signed, but not for this group: never key loss.
		return fmt.Errorf("%w (%w)", ErrNoEntitlement, &OSStatusError{Op: op, Status: st})
	}
	return &OSStatusError{Op: op, Status: st}
}

// cfBytes copies d into Go memory; the caller still releases d.
func cfBytes(d C.CFDataRef) []byte {
	return C.GoBytes(unsafe.Pointer(C.CFDataGetBytePtr(d)), C.int(C.CFDataGetLength(d)))
}

// knownToC reports whether the lookup table has name.
func knownToC(name string) bool {
	return lookupConst(name) != 0
}

func lookupConst(name string) C.CFTypeRef {
	cs := C.CString(name)
	defer C.free(unsafe.Pointer(cs))
	return C.wt_dbkey_lookup(cs)
}

// buildDict turns attrs into a +1 CFMutableDictionary (as a CFTypeRef).
func buildDict(attrs []attr) (C.CFTypeRef, error) {
	d := C.wt_dbkey_dict()
	for _, a := range attrs {
		k := lookupConst(a.Key)
		if k == 0 {
			C.CFRelease(d)
			return 0, fmt.Errorf("%w: unknown Security constant %q", ErrKeychain, a.Key)
		}
		v, err := cfValue(a.Value)
		if err != nil {
			C.CFRelease(d)
			return 0, fmt.Errorf("%s: %w", a.Key, err)
		}
		C.wt_dbkey_set(d, k, v)
		C.CFRelease(v)
	}
	return d, nil
}

// cfValue returns a +1 CF value for one attr value.
func cfValue(v any) (C.CFTypeRef, error) {
	switch v := v.(type) {
	case bool:
		if v {
			return C.wt_dbkey_bool(1), nil
		}
		return C.wt_dbkey_bool(0), nil
	case int:
		return C.wt_dbkey_int(C.int(v)), nil
	case string:
		cs := C.CString(v)
		defer C.free(unsafe.Pointer(cs))
		return C.wt_dbkey_string(cs), nil
	case []byte:
		return C.wt_dbkey_data(unsafe.Pointer(unsafe.SliceData(v)), C.int(len(v))), nil
	case secConst:
		c := lookupConst(string(v))
		if c == 0 {
			return 0, fmt.Errorf("%w: unknown Security constant %q", ErrKeychain, string(v))
		}
		return C.wt_dbkey_retain(c), nil
	case accessControl:
		prot := lookupConst(string(v.Protection))
		if prot == 0 {
			return 0, fmt.Errorf("%w: unknown Security constant %q", ErrKeychain, string(v.Protection))
		}
		pku := C.int(0)
		if v.PrivateKeyUsage {
			pku = 1
		}
		var code C.CFIndex
		ac := C.wt_dbkey_access_control(prot, pku, &code)
		if ac == 0 {
			return 0, statusErr("access control", int32(code))
		}
		return ac, nil
	case []attr:
		return buildDict(v)
	}
	return 0, fmt.Errorf("%w: unsupported attribute value %T", ErrKeychain, v)
}
