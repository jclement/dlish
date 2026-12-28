//go:build race

package api

// isRace is true under the race detector, which makes SQLite in Go far slower.
const isRace = true
