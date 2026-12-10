package secure

import "testing"

// TestWatchmanSession_PublishedThroughTheRealSealer: watchman_session is a
// data kind the Sealer seals; without it the record never reaches the phone.
func TestWatchmanSession_PublishedThroughTheRealSealer(t *testing.T) {
	s := NewSealer(newKeySource(t))
	if _, err := s.Data("dz", "watchman_session-7", "", []byte(`{"session_id":7}`), nil, ""); err != nil {
		t.Fatalf("watchman_session refused: %v", err)
	}
}
