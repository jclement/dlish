//go:build race

package store

// isRace is true under the race detector, which makes SQLite in Go about 40 times slower.
const isRace = true
