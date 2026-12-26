package harness

// GatedChild is a harness whose chat child asks the chat's permission gate
// before a tool runs (Caps.LLM.ChatGate).
type GatedChild interface {
	// GatedChildPATH is the PATH that child is built from, before its
	// relative entries are dropped.
	GatedChildPATH() string
}
