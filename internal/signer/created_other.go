//go:build !linux

package signer

import "os"

// created returns 0, which goes for a file system that does not tell when a file was made.
func created(*os.File) uint64 { return 0 }
