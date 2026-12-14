package sessionhost

// socketTempDir is the temp folder the darwin socket sits in, read as the
// Desktop's NSTemporaryDirectory() reads it: $TMPDIR when set, else the
// per-user temp folder (user), and fallback (os.TempDir) only when there is
// none. A hosted agent session runs without TMPDIR, so os.TempDir() alone
// says /tmp there: a CLI run inside a session would resolve another socket
// than the Desktop and the daemon and start a second host on it (#3056).
func socketTempDir(getenv func(string) string, user func() (string, error), fallback func() string) string {
	if d := getenv("TMPDIR"); d != "" {
		return d
	}
	if d, err := user(); err == nil && d != "" {
		return d
	}
	return fallback()
}
