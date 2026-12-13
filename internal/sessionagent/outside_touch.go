package sessionagent

// OutsideTouchMatcher is the tools whose path arguments the outside-bench
// hook reads (spec 2026-11-18 §6.7) — never Bash.
const OutsideTouchMatcher = "Read|Edit|Write|MultiEdit|NotebookEdit|Glob|Grep"
