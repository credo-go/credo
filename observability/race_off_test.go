//go:build !race

package observability

// raceEnabled reports whether the test binary is built with the race
// detector.
const raceEnabled = false
