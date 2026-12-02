package secure

import "testing"

// TestTuneFeed_PublishedThroughTheRealSealer: the Inbox Tune record is a
// data kind the Sealer seals (without it Data refuses the kind and the
// record never reaches the phone), named tune_feed-<conversation>.
func TestTuneFeed_PublishedThroughTheRealSealer(t *testing.T) {
	s := NewSealer(newKeySource(t))
	rec, err := s.Data("dz", "tune_feed-7", "", []byte(`{"feed":{},"running":false}`), nil, "")
	if err != nil {
		t.Fatalf("tune_feed refused: %v", err)
	}
	if rec.Zone() != "dz" {
		t.Fatalf("zone %q", rec.Zone())
	}
}
