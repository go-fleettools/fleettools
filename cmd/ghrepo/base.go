package main

import "github.com/go-fleettools/fleettools/internal/apibase"

// allowHosts are the --allow-host values: GitHub Enterprise Server hosts the
// token may be sent to besides api.github.com.
var allowHosts []string

// checkBase refuses a --base the token may not be sent to, before any request.
func checkBase(base string) error { return apibase.Check(base, allowHosts) }

// isTestBase reports a loopback http base, which tests use.
func isTestBase(base string) bool { return apibase.IsLoopback(base) }
