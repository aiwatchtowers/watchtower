package watchmanact

import "watchtower/internal/watchman"

// GuardCheckedCall is watchman.GuardCheckedCall.
type GuardCheckedCall = watchman.GuardCheckedCall

// ReadGuardCheckedCall is watchman.ReadGuardCheckedCall.
func ReadGuardCheckedCall(text string) (GuardCheckedCall, error) {
	return watchman.ReadGuardCheckedCall(text)
}
