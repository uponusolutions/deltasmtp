//go:build !race

package benchmark

// raceEnabled reports whether the race detector is on, it allocates by itself.
const raceEnabled = false
