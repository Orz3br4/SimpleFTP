package storage

import (
	"encoding/hex"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"time"
)

// Files of device-to-device transfers wait in a hidden folder of the temp
// dir, one subfolder per transfer, until the receiver downloads them. They
// never appear in the shared folder. Clients cannot reach them through the
// normal file API, because CleanRel rejects dot-prefixed path segments.

var transfersDir = path.Join(tmpDirName, "transfers")

func validTransferID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

// TransferDir creates (if needed) the folder for file index of a transfer
// and returns it as a path usable with StartUpload. Each file gets its own
// folder, so two files with the same name and size never get mixed up when
// an upload is resumed.
func (s *Store) TransferDir(id string, index int) (string, error) {
	if !validTransferID(id) || index < 0 {
		return "", ErrInvalidPath
	}
	rel := path.Join(transfersDir, id, strconv.Itoa(index))
	if err := s.root.MkdirAll(osPath(rel), 0o755); err != nil {
		return "", err
	}
	return rel, nil
}

// OpenTransferFile opens a stored file of a transfer for reading.
func (s *Store) OpenTransferFile(id string, index int, name string) (*os.File, fs.FileInfo, error) {
	if !validTransferID(id) || index < 0 || name == "" || SanitizeName(name) != name {
		return nil, nil, ErrInvalidPath
	}
	return s.Open(path.Join(transfersDir, id, strconv.Itoa(index), name))
}

// RemoveTransferFile deletes one stored file of a transfer.
func (s *Store) RemoveTransferFile(id string, index int, name string) error {
	if !validTransferID(id) || index < 0 || name == "" || SanitizeName(name) != name {
		return ErrInvalidPath
	}
	return mapErr(s.root.Remove(osPath(path.Join(transfersDir, id, strconv.Itoa(index), name))))
}

// RemoveTransfer deletes a transfer's folder and everything in it.
func (s *Store) RemoveTransfer(id string) error {
	if !validTransferID(id) {
		return ErrInvalidPath
	}
	return s.root.RemoveAll(osPath(path.Join(transfersDir, id)))
}

// clearTransfers removes transfer files left over from a previous run;
// transfers live only in memory, so they cannot be resumed. Folders touched
// in the last hour are kept, as another SimpleFTP running on the same
// folder may be using them.
func (s *Store) clearTransfers() {
	f, err := s.root.Open(filepath.FromSlash(transfersDir))
	if err != nil {
		return
	}
	des, _ := f.ReadDir(-1)
	f.Close()
	for _, de := range des {
		if fi, err := de.Info(); err == nil && time.Since(fi.ModTime()) > time.Hour {
			s.root.RemoveAll(filepath.Join(filepath.FromSlash(transfersDir), de.Name()))
		}
	}
}
