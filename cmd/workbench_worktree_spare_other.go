//go:build !darwin

package cmd

// setBackgroundPriority: the background band is macOS's; elsewhere the prep
// runs at its own priority.
func setBackgroundPriority(bool) {}
