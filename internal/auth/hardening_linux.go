package auth

import (
	"errors"
	"syscall"

	"golang.org/x/sys/unix"
)

// DisableCoreDumps also disables dumpability: RLIMIT_CORE alone does not
// prevent dumps on systems that pipe core dumps to an external collector.
func DisableCoreDumps() error {
	if err := syscall.Setrlimit(syscall.RLIMIT_CORE, &syscall.Rlimit{}); err != nil {
		return errors.New("cannot disable process core dumps")
	}
	if unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0) != nil {
		return errors.New("cannot disable process dumpability")
	}
	return nil
}
