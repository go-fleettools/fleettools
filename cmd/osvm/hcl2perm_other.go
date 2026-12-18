//go:build !unix

package main

import (
	"fmt"
	"os"
)

// checkSecretFile: there is no POSIX mode to read here, so the file is refused
// rather than trusted.
func checkSecretFile(path string, _ os.FileInfo) error {
	return fmt.Errorf("%s: secrets.hcl2 permissions cannot be verified on this platform; use secure.yaml", path)
}
