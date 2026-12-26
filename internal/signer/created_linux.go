package signer

import (
	"os"

	"golang.org/x/sys/unix"
)

// created returns when a file was made, in nanoseconds, or 0 if its file system does not tell. Nothing can set it, so a
// copy of a file has another.
func created(f *os.File) uint64 {
	var s unix.Statx_t
	err := unix.Statx(int(f.Fd()), "", unix.AT_EMPTY_PATH, unix.STATX_BTIME, &s) //nolint:gosec // Descriptors are small.
	if err != nil || s.Mask&unix.STATX_BTIME == 0 {
		return 0
	}
	return uint64(s.Btime.Sec)*1e9 + uint64(s.Btime.Nsec) //nolint:gosec // No file is from before 1970.
}
