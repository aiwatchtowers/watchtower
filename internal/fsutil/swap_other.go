//go:build !darwin && !linux

package fsutil

// renameSwapOS has no atomic exchange on this platform.
func renameSwapOS(string, string) error {
	return ErrSwapUnsupported
}
