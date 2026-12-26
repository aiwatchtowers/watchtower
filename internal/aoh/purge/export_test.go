package purge

// SetReadPages sets the page cap of one record read for a test and returns
// the restore.
func SetReadPages(n int) (restore func()) {
	old := readPages
	readPages = n
	return func() { readPages = old }
}
