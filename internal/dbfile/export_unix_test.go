//go:build unix

package dbfile

// HeldDescriptors is the number of descriptors Classify keeps open.
func HeldDescriptors() int {
	held.Lock()
	defer held.Unlock()
	return len(held.byInode) + len(held.stray)
}
