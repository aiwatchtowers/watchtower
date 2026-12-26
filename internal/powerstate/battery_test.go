package powerstate

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestOnBattery(t *testing.T) {
	t.Cleanup(func() { setBatteryReader(nil) })

	on, err := OnBattery()
	assert.NoError(t, err)
	assert.False(t, on, "no reader reads as mains power")

	setBatteryReader(func() (bool, error) { return true, nil })
	on, err = OnBattery()
	assert.NoError(t, err)
	assert.True(t, on)

	boom := errors.New("read failed")
	setBatteryReader(func() (bool, error) { return false, boom })
	_, err = OnBattery()
	assert.ErrorIs(t, err, boom, "the caller learns that the source is unknown")
}
