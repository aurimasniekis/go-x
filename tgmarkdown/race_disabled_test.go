//go:build !race

package tgmarkdown

// raceEnabled reports whether the race detector is on. Its instrumentation slows code down unevenly, so timing
// comparisons are not run under it.
const raceEnabled = false
