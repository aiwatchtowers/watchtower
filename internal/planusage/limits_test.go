package planusage

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDecodeWindowLimits_UnknownProjectionIsStorageError(t *testing.T) {
	for _, text := range []string{"null", "{}", `[{"key":"q","percent":1,"projection":{"state":"unknown"}}]`, `[{"key":"q","percent":-1,"projection":{"state":"safe"}}]`,
		`[{"key":"q","projection":{"state":"safe","rate_per_hour":0}}]`,
		`[{"key":"q","percent":null,"projection":{"state":"safe","rate_per_hour":0}}]`,
		`[{"key":"q","percent":1,"projection":{"state":"safe","rate_per_hour":null}}]`} {
		_, err := DecodeWindowLimits(text)
		require.Error(t, err)
	}
}
