// Package all registers every harness module this build ships: the one
// file that imports the modules (spec 2026-12-13-harness-modules-design,
// "the registry line"). main, and a test main that needs the real set,
// import it for its side effect; every other package reaches a module
// through internal/harness only.
//
// Order here is registration order, the display order: claude, codex,
// ollama first. Each module adds its blank import when it moves in (plan
// 2026-12-13-harness-modules-phase0, Tasks 2–4).
package all
