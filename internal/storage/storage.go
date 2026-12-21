// Package storage provides safe access to the shared directory.
//
// All file system access goes through an os.Root, so client supplied paths
// can never escape the shared directory (including through symlinks).
package storage

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// tmpDirName holds uploads that are still in progress. It is hidden from
// listings and cannot be addressed by clients (dot-prefixed paths are rejected).
const tmpDirName = ".simpleftp-tmp"

// maxNameBytes keeps file names well under the 255-byte limit of most file systems,
// leaving room for a " (n)" suffix.
const maxNameBytes = 200

var (
	ErrInvalidPath = errors.New("invalid path")
	ErrNotFound    = errors.New("not found")
	ErrIsDir       = errors.New("is a directory")
	ErrNotDir      = errors.New("not a directory")
)

// Entry describes one item in a directory listing.
type Entry struct {
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
	IsDir   bool      `json:"isDir"`
}

// Store is the shared directory.
type Store struct {
	dir  string
	root *os.Root

	mu      sync.Mutex
	pending map[string]struct{} // final names reserved by in-flight renames

	umu     sync.Mutex
	uploads map[string]*upload // resumable uploads in progress, by ID
}

// Open opens (creating if needed) the shared directory.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	if err := root.MkdirAll(tmpDirName, 0o755); err != nil {
		root.Close()
		return nil, fmt.Errorf("create temp dir: %w", err)
	}
	s := &Store{dir: dir, root: root, pending: map[string]struct{}{}, uploads: map[string]*upload{}}
	s.removeStaleParts(staleAfter)
	s.clearTransfers()
	s.loadUploads()
	return s, nil
}

// staleAfter is the age at which a leftover partial upload is deleted. Only
// old ones are removed, because another SimpleFTP running on the same folder
// may be writing the recent ones right now.
const staleAfter = 24 * time.Hour

func (s *Store) removeStaleParts(age time.Duration) {
	f, err := s.root.Open(tmpDirName)
	if err != nil {
		return
	}
	des, _ := f.ReadDir(-1)
	f.Close()
	for _, de := range des {
		if !strings.HasSuffix(de.Name(), ".part") {
			continue
		}
		if fi, err := de.Info(); err == nil && time.Since(fi.ModTime()) > age {
			s.root.Remove(filepath.Join(tmpDirName, de.Name()))
		}
	}
}

// Dir returns the shared directory's path on disk.
func (s *Store) Dir() string { return s.dir }

// Close releases the store.
func (s *Store) Close() error {
	s.umu.Lock()
	for _, u := range s.uploads {
		u.io.Lock()
		u.mu.Lock()
		if u.f != nil {
			u.f.Close()
			u.f = nil
		}
		u.mu.Unlock()
		u.io.Unlock()
	}
	s.umu.Unlock()
	return s.root.Close()
}

// CleanRel validates a client supplied, slash separated path relative to the
// shared directory. It returns "." for the root. Parent references, absolute
// paths, drive letters and hidden (dot-prefixed) segments are rejected.
func CleanRel(p string) (string, error) {
	p = strings.ReplaceAll(p, `\`, "/")
	p = strings.Trim(p, "/")
	if p == "" {
		return ".", nil
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") || strings.ContainsAny(seg, ":\x00") {
			return "", ErrInvalidPath
		}
	}
	return p, nil
}

func osPath(rel string) string { return filepath.FromSlash(rel) }

func mapErr(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNotFound
	}
	return err
}

// List returns the visible entries of a directory: folders first, then files,
// each sorted by name.
func (s *Store) List(rel string) ([]Entry, error) {
	f, err := s.root.Open(osPath(rel))
	if err != nil {
		return nil, mapErr(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, ErrNotDir
	}
	des, err := f.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	entries := make([]Entry, 0, len(des))
	for _, de := range des {
		if strings.HasPrefix(de.Name(), ".") {
			continue
		}
		fi, err := de.Info()
		if err != nil {
			continue // removed while listing
		}
		// Only plain files and folders; symlinks and devices are not shown.
		if !fi.Mode().IsRegular() && !fi.IsDir() {
			continue
		}
		e := Entry{Name: de.Name(), ModTime: fi.ModTime(), IsDir: fi.IsDir()}
		if !fi.IsDir() {
			e.Size = fi.Size()
		}
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	return entries, nil
}

// Open opens a regular file for reading.
func (s *Store) Open(rel string) (*os.File, fs.FileInfo, error) {
	if rel == "." {
		return nil, nil, ErrIsDir
	}
	f, err := s.root.Open(osPath(rel))
	if err != nil {
		return nil, nil, mapErr(err)
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if info.IsDir() {
		f.Close()
		return nil, nil, ErrIsDir
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, nil, ErrNotFound
	}
	return f, info, nil
}

// Save streams r into a new file named name inside dirRel. The data is written
// to a temporary file first, so a failed upload never leaves a partial file
// behind. If the name is taken, " (1)", " (2)", ... is appended. It returns the
// final file name and the number of bytes written.
func (s *Store) Save(dirRel, name string, r io.Reader) (string, int64, error) {
	if err := s.checkDir(dirRel); err != nil {
		return "", 0, err
	}
	name = SanitizeName(name)

	tmp := filepath.Join(tmpDirName, randomHex(8)+".part")
	f, err := s.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", 0, err
	}
	n, err := io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		s.root.Remove(tmp)
		return "", n, err
	}

	final, release, err := s.reserve(dirRel, name)
	if err != nil {
		s.root.Remove(tmp)
		return "", n, err
	}
	defer release()
	if err := s.root.Rename(tmp, filepath.Join(osPath(dirRel), final)); err != nil {
		s.root.Remove(tmp)
		return "", n, err
	}
	return final, n, nil
}

func (s *Store) checkDir(rel string) error {
	info, err := s.root.Stat(osPath(rel))
	if err != nil {
		return mapErr(err)
	}
	if !info.IsDir() {
		return ErrNotDir
	}
	return nil
}

// reserve picks a free name in dirRel and holds it until release is called.
func (s *Store) reserve(dirRel, name string) (string, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 0; i < 10000; i++ {
		cand := name
		if i > 0 {
			cand = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		// Lower-cased so that case-insensitive file systems (Windows, macOS) are handled.
		key := strings.ToLower(path.Join(dirRel, cand))
		if _, taken := s.pending[key]; taken {
			continue
		}
		_, err := s.root.Lstat(filepath.Join(osPath(dirRel), cand))
		if err == nil {
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", nil, err
		}
		s.pending[key] = struct{}{}
		return cand, func() {
			s.mu.Lock()
			delete(s.pending, key)
			s.mu.Unlock()
		}, nil
	}
	return "", nil, fmt.Errorf("no free file name for %q", name)
}

var reservedWindowsNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM0": true, "COM1": true, "COM2": true, "COM3": true, "COM4": true,
	"COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT0": true, "LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true,
	"LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// SanitizeName turns a client supplied file name into one that is safe on
// Windows, macOS and Linux. Any directory part is dropped.
func SanitizeName(name string) string {
	name = strings.ReplaceAll(name, `\`, "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	var b strings.Builder
	for _, r := range name {
		switch {
		case r < 0x20 || r == 0x7f:
			// drop control characters
		case strings.ContainsRune(`<>:"|?*`, r):
			b.WriteRune('_')
		default:
			b.WriteRune(r) // invalid UTF-8 becomes U+FFFD here
		}
	}
	name = strings.TrimSpace(b.String())
	name = strings.TrimRight(name, ". ") // Windows strips these silently
	name = strings.TrimLeft(name, ".")   // no hidden files
	name = strings.TrimSpace(name)
	if name == "" {
		name = "file"
	}
	stem, _, _ := strings.Cut(name, ".")
	if reservedWindowsNames[strings.ToUpper(strings.TrimSpace(stem))] {
		name = "_" + name
	}
	if len(name) > maxNameBytes {
		ext := path.Ext(name)
		if len(ext) > 20 {
			ext = ""
		}
		name = truncateUTF8(strings.TrimSuffix(name, ext), maxNameBytes-len(ext)) + ext
	}
	return name
}

func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}
