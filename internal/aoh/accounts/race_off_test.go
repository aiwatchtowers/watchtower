//go:build !race

package accounts_test

// raceSlowdown scales CPU-time bounds for the race detector's overhead
// (the same convention as internal/db).
const raceSlowdown = 1
