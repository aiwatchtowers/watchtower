package host

import (
	"fmt"
	"os"
	"strings"
)

// bootID names this boot of the host (/proc/sys/kernel/random/boot_id): a
// reading of the boot clock is comparable only within one boot.
func bootID() (string, error) {
	raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", fmt.Errorf("aoh host: reading the boot id: %w", err)
	}
	id := strings.TrimSpace(string(raw))
	if id == "" {
		return "", fmt.Errorf("aoh host: the boot id is empty")
	}
	return id, nil
}
