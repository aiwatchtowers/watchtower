package localsetup

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// Machine is what decides which models suit this computer.
type Machine struct {
	MemoryGB  int   // GiB, rounded down: a Mac sold with 48 GB has 48
	FreeBytes int64 // on the disk of the home folder
	// Left is the last download (ReadPull), the zero value when there is
	// none: Ollama keeps what it has of one that did not finish.
	Left PullState
}

// FreeGB is the free space in decimal GB, rounded down.
func (m Machine) FreeGB() int { return int(m.FreeBytes / bytesPerGB) }

// leftOf is how much of model an unfinished download has brought already.
func (m Machine) leftOf(model Model) int64 {
	if m.Left.Model != model.Tag || m.Left.State == PullDone {
		return 0
	}
	return m.Left.Done
}

func wholeGiB(bytes uint64) int { return int(bytes >> 30) }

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
		MemoryGB: wholeGiB(memory),
		// Bsize is uint32 on darwin and int64 on linux; uint64 fits both.
		FreeBytes: int64(disk.Bavail * uint64(disk.Bsize)),
	}, nil
}
