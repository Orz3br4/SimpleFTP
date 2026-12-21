package storage

import (
	"errors"

	"golang.org/x/sys/windows"
)

// FreeSpace returns the bytes available to this user on the shared directory's volume.
func (s *Store) FreeSpace() (uint64, error) {
	p, err := windows.UTF16PtrFromString(s.dir)
	if err != nil {
		return 0, err
	}
	var avail, total, free uint64
	if err := windows.GetDiskFreeSpaceEx(p, &avail, &total, &free); err != nil {
		return 0, err
	}
	return avail, nil
}

// IsDiskFull reports whether err means the volume ran out of space.
func IsDiskFull(err error) bool {
	return errors.Is(err, windows.ERROR_DISK_FULL) || errors.Is(err, windows.ERROR_HANDLE_DISK_FULL)
}
