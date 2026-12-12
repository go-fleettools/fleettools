//go:build race

package main

// raceOn: the race detector reserves terabytes of address space for its
// shadow memory, which no RLIMIT_AS can allow (ThreadSanitizer failed to
// allocate under a 2 GiB limit in CI, `go test -race`).
const raceOn = true
