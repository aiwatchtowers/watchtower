package localsetup

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// Machine is what decides which models suit this computer.
type Machine struct {
	MemoryGB  int   // GiB, rounded down: a Mac sold with 48 GB has 48
	FreeBytes int64 // on the disk of the home folder
}

// ReadMachine reads the memory, and the free space of the disk that holds home.
func ReadMachine(home string) (Machine, error) {
	memory, err := memoryBytes()
	if err != nil {
		return Machine{}, fmt.Errorf("reading the memory size: %w", err)
	}
	var disk unix.Statfs_t
	if err := unix.Statfs(home, &disk); err != nil {
		return Machine{}, fmt.Errorf("reading the free space of %s: %w", home, err)
	}
	return Machine{
		MemoryGB: int(memory >> 30),
		// Bsize is uint32 on darwin and int64 on linux; uint64 fits both.
		FreeBytes: int64(disk.Bavail * uint64(disk.Bsize)),
	}, nil
}
