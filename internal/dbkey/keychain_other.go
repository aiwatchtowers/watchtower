//go:build !darwin

package dbkey

// SystemKeychain is the platform Keychain; off darwin there is none, so a
// Store built on it creates plaintext workspaces and refuses mac ones.
func SystemKeychain() Keychain { return nil }
