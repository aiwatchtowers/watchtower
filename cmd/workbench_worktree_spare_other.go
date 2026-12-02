//go:build !darwin

package cmd

// lowerToBackgroundPriority: the background band is macOS's; elsewhere the
// prep runs at its own priority.
func lowerToBackgroundPriority() {}
