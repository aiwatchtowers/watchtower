//go:build !darwin

package dbkey

// SystemKeychain is the platform Keychain; off darwin there is none, so a
// Store built on it makes dev keys (a key file) and cannot load a Mac's.
func SystemKeychain() Keychain { return nil }
