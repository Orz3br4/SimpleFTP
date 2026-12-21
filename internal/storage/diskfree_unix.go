//go:build unix

package storage

import (
	"errors"

	"golang.org/x/sys/unix"
)

// FreeSpace returns the bytes available to this user on the shared directory's volume.
func (s *Store) FreeSpace() (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(s.dir, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

// IsDiskFull reports whether err means the volume ran out of space.
func IsDiskFull(err error) bool {
	return errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT)
}
