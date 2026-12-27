//go:build !darwin

package macload

type unsupportedReader struct{}

// NewReader returns a Reader that always answers ErrUnsupported.
func NewReader() Reader { return unsupportedReader{} }

func (unsupportedReader) Read() (Counters, error) { return Counters{}, ErrUnsupported }
