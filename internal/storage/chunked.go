package storage

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Resumable (chunked) uploads.
//
// StartUpload creates <id>.upload in the temp dir at its full size and
// <id>.json describing which chunks have arrived. Each chunk is written
// straight to its offset, so finishing is a rename: no merge step, and no
// second copy on disk. The JSON is rewritten after every chunk, so an upload
// can resume even after SimpleFTP restarts.

const (
	// ChunkSize is the size of every chunk except the last.
	ChunkSize = 8 << 20
	// uploadTTL is how long an upload may sit idle before it is discarded.
	uploadTTL = 24 * time.Hour
	// maxActiveUploads caps unfinished uploads, so the temp dir cannot be filled with them.
	maxActiveUploads = 200
)

var (
	ErrUploadNotFound = errors.New("upload not found")
	ErrIncomplete     = errors.New("upload incomplete")
	ErrBadChunk       = errors.New("bad chunk index or length")
	ErrChecksum       = errors.New("chunk checksum mismatch")
	ErrTooManyUploads = errors.New("too many uploads in progress")
	ErrInvalidSize    = errors.New("invalid size")
)

type uploadMeta struct {
	ID           string    `json:"id"`
	Dir          string    `json:"dir"`
	Name         string    `json:"name"`
	Size         int64     `json:"size"`
	ChunkSize    int64     `json:"chunkSize"`
	LastModified int64     `json:"lastModified"`
	Received     []byte    `json:"received"` // bitset, one bit per chunk
	Created      time.Time `json:"created"`
	Updated      time.Time `json:"updated"`
}

func (m *uploadMeta) chunks() int {
	if m.Size == 0 {
		return 0
	}
	return int((m.Size + m.ChunkSize - 1) / m.ChunkSize)
}

func (m *uploadMeta) chunkLen(i int) int64 {
	return min(m.ChunkSize, m.Size-int64(i)*m.ChunkSize)
}

func (m *uploadMeta) has(i int) bool { return m.Received[i/8]&(1<<(i%8)) != 0 }
func (m *uploadMeta) set(i int)      { m.Received[i/8] |= 1 << (i % 8) }

func (m *uploadMeta) missing() []int {
	out := []int{}
	for i := 0; i < m.chunks(); i++ {
		if !m.has(i) {
			out = append(out, i)
		}
	}
	return out
}

// UploadStatus is what clients need to continue an upload.
type UploadStatus struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Size          int64  `json:"size"`
	ChunkSize     int64  `json:"chunkSize"`
	TotalChunks   int    `json:"totalChunks"`
	Missing       []int  `json:"missing"`
	ReceivedBytes int64  `json:"receivedBytes"`
	Resumed       bool   `json:"resumed"`
}

func (m *uploadMeta) status(resumed bool) UploadStatus {
	missing := m.missing()
	recv := m.Size
	for _, i := range missing {
		recv -= m.chunkLen(i)
	}
	return UploadStatus{
		ID: m.ID, Name: m.Name, Size: m.Size, ChunkSize: m.ChunkSize,
		TotalChunks: m.chunks(), Missing: missing, ReceivedBytes: recv, Resumed: resumed,
	}
}

// Completed describes a finished upload.
type Completed struct {
	Dir     string
	Name    string
	Size    int64
	Elapsed time.Duration
}

type upload struct {
	// io is held shared while chunk data is written and exclusively while the
	// file is closed (complete / cancel), so a file is never closed mid-write.
	io sync.RWMutex

	mu   sync.Mutex // guards the fields below
	meta uploadMeta
	f    *os.File // opened lazily after a restart
	done bool
}

func partPath(id string) string { return filepath.Join(tmpDirName, id+".upload") }
func metaPath(id string) string { return filepath.Join(tmpDirName, id+".json") }

func validID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

var chunkBufs = sync.Pool{New: func() any { b := make([]byte, ChunkSize); return &b }}

// StartUpload begins a resumable upload, or returns the unfinished one for
// the same file (same folder, name, size and modification time) so that the
// client only sends what is missing. beforeCreate runs only when a new upload
// is about to be created, e.g. to check free disk space.
func (s *Store) StartUpload(dirRel, name string, size, lastModified int64, beforeCreate func() error) (UploadStatus, error) {
	if size < 0 {
		return UploadStatus{}, ErrInvalidSize
	}
	if err := s.checkDir(dirRel); err != nil {
		return UploadStatus{}, err
	}
	name = SanitizeName(name)
	s.expireUploads()

	s.umu.Lock()
	defer s.umu.Unlock()
	for _, u := range s.uploads {
		u.mu.Lock()
		m := &u.meta
		same := !u.done && m.Dir == dirRel && m.Name == name && m.Size == size && m.LastModified == lastModified
		st := m.status(true)
		u.mu.Unlock()
		if same {
			return st, nil
		}
	}
	if len(s.uploads) >= maxActiveUploads {
		return UploadStatus{}, ErrTooManyUploads
	}
	if beforeCreate != nil {
		if err := beforeCreate(); err != nil {
			return UploadStatus{}, err
		}
	}

	id := randomHex(16)
	f, err := s.root.OpenFile(partPath(id), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return UploadStatus{}, err
	}
	// Allocating the full size up front fails fast if the disk cannot hold it.
	if err := f.Truncate(size); err != nil {
		f.Close()
		s.root.Remove(partPath(id))
		return UploadStatus{}, err
	}
	now := time.Now()
	u := &upload{f: f, meta: uploadMeta{
		ID: id, Dir: dirRel, Name: name, Size: size, ChunkSize: ChunkSize,
		LastModified: lastModified, Created: now, Updated: now,
	}}
	u.meta.Received = make([]byte, (u.meta.chunks()+7)/8)
	if err := s.saveMeta(&u.meta); err != nil {
		f.Close()
		s.root.Remove(partPath(id))
		return UploadStatus{}, err
	}
	s.uploads[id] = u
	return u.meta.status(false), nil
}

func (s *Store) getUpload(id string) (*upload, error) {
	if !validID(id) {
		return nil, ErrUploadNotFound
	}
	s.umu.Lock()
	u := s.uploads[id]
	s.umu.Unlock()
	if u == nil {
		return nil, ErrUploadNotFound
	}
	return u, nil
}

// UploadState reports which chunks of an upload are still missing.
func (s *Store) UploadState(id string) (UploadStatus, error) {
	u, err := s.getUpload(id)
	if err != nil {
		return UploadStatus{}, err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.done {
		return UploadStatus{}, ErrUploadNotFound
	}
	return u.meta.status(true), nil
}

// WriteChunk stores chunk index of an upload. r must hold exactly the chunk's
// bytes; if crc is non-nil the data must match it (CRC-32, IEEE).
// Writing a chunk that already arrived is allowed and harmless.
func (s *Store) WriteChunk(id string, index int, r io.Reader, crc *uint32) error {
	u, err := s.getUpload(id)
	if err != nil {
		return err
	}
	u.mu.Lock()
	if u.done {
		u.mu.Unlock()
		return ErrUploadNotFound
	}
	if index < 0 || index >= u.meta.chunks() {
		u.mu.Unlock()
		return ErrBadChunk
	}
	length := u.meta.chunkLen(index)
	offset := int64(index) * u.meta.ChunkSize
	u.mu.Unlock()

	bp := chunkBufs.Get().(*[]byte)
	defer chunkBufs.Put(bp)
	buf := (*bp)[:length]
	if _, err := io.ReadFull(r, buf); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
			return ErrBadChunk // shorter than the chunk
		}
		return err
	}
	var extra [1]byte
	if n, _ := io.ReadFull(r, extra[:]); n > 0 {
		return ErrBadChunk // longer than the chunk
	}
	if crc != nil && crc32.ChecksumIEEE(buf) != *crc {
		return ErrChecksum
	}

	u.io.RLock()
	u.mu.Lock()
	if u.done {
		u.mu.Unlock()
		u.io.RUnlock()
		return ErrUploadNotFound
	}
	f, err := s.uploadFile(u)
	u.mu.Unlock()
	if err == nil {
		_, err = f.WriteAt(buf, offset)
	}
	u.io.RUnlock()
	if err != nil {
		return err
	}

	u.mu.Lock()
	defer u.mu.Unlock()
	if u.done {
		return ErrUploadNotFound
	}
	u.meta.set(index)
	u.meta.Updated = time.Now()
	return s.saveMeta(&u.meta)
}

// uploadFile returns the open data file, opening it after a restart. Called with u.mu held.
func (s *Store) uploadFile(u *upload) (*os.File, error) {
	if u.f == nil {
		f, err := s.root.OpenFile(partPath(u.meta.ID), os.O_RDWR, 0)
		if err != nil {
			return nil, err
		}
		u.f = f
	}
	return u.f, nil
}

// CompleteUpload moves a fully received upload into place, appending
// " (1)" etc. if the name is taken. It returns ErrIncomplete if chunks are missing.
func (s *Store) CompleteUpload(id string) (Completed, error) {
	u, err := s.getUpload(id)
	if err != nil {
		return Completed{}, err
	}
	u.io.Lock() // wait for in-flight chunk writes
	defer u.io.Unlock()

	u.mu.Lock()
	if u.done {
		u.mu.Unlock()
		return Completed{}, ErrUploadNotFound
	}
	if n := len(u.meta.missing()); n > 0 {
		u.mu.Unlock()
		return Completed{}, fmt.Errorf("%w: %d chunks missing", ErrIncomplete, n)
	}
	if u.f != nil {
		err := u.f.Close()
		u.f = nil
		if err != nil {
			u.mu.Unlock()
			return Completed{}, err
		}
	}
	meta := u.meta
	u.mu.Unlock()

	if err := s.checkDir(meta.Dir); err != nil {
		return Completed{}, err
	}
	final, release, err := s.reserve(meta.Dir, meta.Name)
	if err != nil {
		return Completed{}, err
	}
	defer release()
	if err := s.root.Rename(partPath(id), filepath.Join(osPath(meta.Dir), final)); err != nil {
		return Completed{}, err
	}

	u.mu.Lock()
	u.done = true
	u.mu.Unlock()
	s.root.Remove(metaPath(id))
	s.umu.Lock()
	delete(s.uploads, id)
	s.umu.Unlock()
	return Completed{Dir: meta.Dir, Name: final, Size: meta.Size, Elapsed: time.Since(meta.Created)}, nil
}

// CancelUpload discards an upload and its data.
func (s *Store) CancelUpload(id string) error {
	u, err := s.getUpload(id)
	if err != nil {
		return err
	}
	u.io.Lock()
	defer u.io.Unlock()
	u.mu.Lock()
	if u.done {
		u.mu.Unlock()
		return ErrUploadNotFound
	}
	u.done = true
	if u.f != nil {
		u.f.Close()
		u.f = nil
	}
	u.mu.Unlock()

	s.root.Remove(partPath(id))
	s.root.Remove(metaPath(id))
	s.umu.Lock()
	delete(s.uploads, id)
	s.umu.Unlock()
	return nil
}

// expireUploads cancels uploads idle for longer than uploadTTL. An upload is
// idle only if its data file was not touched either, which also covers a
// second SimpleFTP instance working on the same folder.
func (s *Store) expireUploads() {
	var stale []string
	s.umu.Lock()
	for id, u := range s.uploads {
		u.mu.Lock()
		old := time.Since(u.meta.Updated) > uploadTTL
		u.mu.Unlock()
		if !old {
			continue
		}
		if fi, err := s.root.Stat(partPath(id)); err == nil && time.Since(fi.ModTime()) <= uploadTTL {
			continue
		}
		stale = append(stale, id)
	}
	s.umu.Unlock()
	for _, id := range stale {
		s.CancelUpload(id)
	}
}

// saveMeta writes the upload's state atomically (temp file + rename).
func (s *Store) saveMeta(m *uploadMeta) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	tmp := metaPath(m.ID) + ".tmp"
	if err := s.root.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return s.root.Rename(tmp, metaPath(m.ID))
}

// loadUploads restores unfinished uploads from a previous run and removes
// broken or expired ones.
func (s *Store) loadUploads() {
	f, err := s.root.Open(tmpDirName)
	if err != nil {
		return
	}
	des, _ := f.ReadDir(-1)
	f.Close()

	known := map[string]bool{}
	for _, de := range des {
		id, ok := strings.CutSuffix(de.Name(), ".json")
		if !ok || !validID(id) {
			continue
		}
		known[id] = true
		if m, ok := s.readMeta(id); ok {
			s.uploads[id] = &upload{meta: m}
			continue
		}
		s.root.Remove(metaPath(id))
		s.root.Remove(partPath(id))
	}
	// Data files without state, and half-written state files, are leftovers
	// of a crash. Young ones may belong to another instance that is just
	// creating them, so only old ones are removed.
	for _, de := range des {
		name := de.Name()
		id, isPart := strings.CutSuffix(name, ".upload")
		if !(isPart && !known[id]) && !strings.HasSuffix(name, ".json.tmp") {
			continue
		}
		if fi, err := de.Info(); err == nil && time.Since(fi.ModTime()) > time.Hour {
			s.root.Remove(filepath.Join(tmpDirName, name))
		}
	}
}

func (s *Store) readMeta(id string) (uploadMeta, bool) {
	data, err := s.root.ReadFile(metaPath(id))
	if err != nil {
		return uploadMeta{}, false
	}
	var m uploadMeta
	if json.Unmarshal(data, &m) != nil || m.ID != id || m.Size < 0 || m.ChunkSize <= 0 || m.ChunkSize > ChunkSize {
		return uploadMeta{}, false
	}
	if len(m.Received) != (m.chunks()+7)/8 {
		return uploadMeta{}, false
	}
	if m.Dir != "." {
		if dir, err := CleanRel(m.Dir); err != nil || dir != m.Dir {
			return uploadMeta{}, false
		}
	}
	if SanitizeName(m.Name) != m.Name || path.Base(m.Name) != m.Name {
		return uploadMeta{}, false
	}
	fi, err := s.root.Stat(partPath(id))
	if err != nil || fi.Size() != m.Size {
		return uploadMeta{}, false
	}
	if time.Since(m.Updated) > uploadTTL && time.Since(fi.ModTime()) > uploadTTL {
		return uploadMeta{}, false
	}
	return m, true
}
