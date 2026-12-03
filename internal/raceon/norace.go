// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

//go:build !race

// Package raceon says whether the binary was built with the race detector,
// whose instrumentation changes allocation counts.
package raceon

// Enabled is true under "go test -race".
const Enabled = false
