//go:build !race

package watchman

// raceEnabled drops the wall-clock bound of TestClassify_RecastIsBounded: the
// race detector makes each read several times slower.
const raceEnabled = false
