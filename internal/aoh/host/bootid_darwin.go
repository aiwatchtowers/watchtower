package host

import (
	"fmt"
	"strings"

	"golang.org/x/sys/unix"
)

// bootID names this boot of the host (kern.bootsessionuuid): a reading of
// the boot clock is comparable only within one boot.
func bootID() (string, error) {
	id, err := unix.Sysctl("kern.bootsessionuuid")
	if err != nil {
		return "", fmt.Errorf("aoh host: reading the boot id: %w", err)
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return "", fmt.Errorf("aoh host: the boot id is empty")
	}
	return id, nil
}
