package secure

import "testing"

// TestOrchestratorKinds_PublishedThroughTheRealSealer: the three
// orchestrator kinds are data kinds the Sealer seals (#2731).
func TestOrchestratorKinds_PublishedThroughTheRealSealer(t *testing.T) {
	s := NewSealer(newKeySource(t))
	for _, name := range []string{"orchestrator_feed-7", "orchestrator_setup-7", "orchestrator_chat-7"} {
		if _, err := s.Data("dz", name, "", []byte(`{"workbench_id":7}`), nil, ""); err != nil {
			t.Fatalf("%s refused: %v", name, err)
		}
	}
}
