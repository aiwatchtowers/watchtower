package powerstate

// batteryReader reports whether the Mac draws its power from the battery.
// Like reader it is nil until main calls UseSystemReader.
var batteryReader func() (bool, error)

// OnBattery reports whether this Mac runs on battery power. With no reader
// installed (tests, non-darwin, cgo off) it is false; an error means the power
// source could not be read, and the caller decides what that counts as.
func OnBattery() (bool, error) {
	mu.RLock()
	r := batteryReader
	mu.RUnlock()
	if r == nil {
		return false, nil
	}
	return r()
}

// SetBatteryReaderForTest installs r as what OnBattery asks and returns a
// restore that puts the previous reader back.
func SetBatteryReaderForTest(r func() (bool, error)) (restore func()) {
	mu.RLock()
	old := batteryReader
	mu.RUnlock()
	setBatteryReader(r)
	return func() { setBatteryReader(old) }
}

func setBatteryReader(r func() (bool, error)) {
	mu.Lock()
	batteryReader = r
	mu.Unlock()
}
