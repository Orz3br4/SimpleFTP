package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

const (
	chunkParallel = 3
	maxRetries    = 6
	maxBackoff    = 15 * time.Second
	// chunkTimeout ends a chunk on a connection that silently died. 8 MB in
	// this time is well below any usable Wi-Fi speed.
	chunkTimeout = 5 * time.Minute
)

type uploadStatus struct {
	ID            string `json:"id"`
	Size          int64  `json:"size"`
	ChunkSize     int64  `json:"chunkSize"`
	Missing       []int  `json:"missing"`
	ReceivedBytes int64  `json:"receivedBytes"`
	Resumed       bool   `json:"resumed"`
}

// Uploaded says how an upload went.
type Uploaded struct {
	Name    string // on the host; differs from the local name if that was taken
	Size    int64
	Resumed int64 // bytes the host already had from an earlier attempt
}

// Upload sends a local file to a shared folder, with the same resumable
// chunked upload the web page uses: sending the same unchanged file again
// after an interruption continues where it stopped.
func (c *Client) Upload(ctx context.Context, local, dir string, progress func(done, total int64)) (Uploaded, error) {
	f, err := os.Open(local)
	if err != nil {
		return Uploaded{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return Uploaded{}, err
	}
	if !info.Mode().IsRegular() {
		return Uploaded{}, fmt.Errorf("%s 不是一般檔案", local)
	}

	var st uploadStatus
	err = c.postJSON(ctx, "/api/uploads", map[string]any{
		"path": CleanRemote(dir), "name": filepath.Base(local),
		"size": info.Size(), "lastModified": info.ModTime().UnixMilli(),
	}, &st)
	if err != nil {
		return Uploaded{}, err
	}
	if st.ChunkSize <= 0 {
		return Uploaded{}, errors.New("主機的回應不正確")
	}
	res := Uploaded{Size: info.Size()}
	if st.Resumed {
		res.Resumed = st.ReceivedBytes
	}

	u := &upload{c: c, f: f, st: st, done: st.ReceivedBytes, progress: progress}
	missing := st.Missing
	for range 3 {
		if err := u.sendAll(ctx, missing); err != nil {
			return res, err
		}
		// A file that changed while being read would arrive as a mix.
		if now, err := os.Stat(local); err != nil || now.Size() != info.Size() || !now.ModTime().Equal(info.ModTime()) {
			c.do(ctx, "DELETE", "/api/uploads/"+st.ID, nil, nil, nil)
			return res, errors.New("檔案在傳送途中被修改，已取消")
		}
		var done struct {
			Name string `json:"name"`
		}
		err := c.postJSON(ctx, "/api/uploads/"+st.ID+"/complete", nil, &done)
		if err == nil {
			res.Name = done.Name
			return res, nil
		}
		var api *APIError
		if !errors.As(err, &api) || api.Status != 409 {
			return res, err
		}
		// The host lacks chunks after all, e.g. it restarted meanwhile.
		var again uploadStatus
		if err := c.do(ctx, "GET", "/api/uploads/"+st.ID, nil, nil, &again); err != nil {
			return res, err
		}
		missing = again.Missing
		u.done = again.ReceivedBytes
	}
	return res, errors.New("主機一直沒有收齊檔案")
}

type upload struct {
	c        *Client
	f        *os.File
	st       uploadStatus
	mu       sync.Mutex
	done     int64
	progress func(done, total int64)
}

func (u *upload) add(n int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.done += n
	if u.progress != nil {
		u.progress(u.done, u.st.Size)
	}
}

// sendAll sends the chunks, a few at a time, and stops at the first that
// cannot be delivered.
func (u *upload) sendAll(ctx context.Context, missing []int) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	u.add(0)
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range min(chunkParallel, len(missing)) {
		wg.Go(func() {
			buf := make([]byte, u.st.ChunkSize)
			for i := range jobs {
				if err := u.sendChunk(ctx, i, buf); err != nil {
					cancel(err)
					return
				}
			}
		})
	}
feed:
	for _, i := range missing {
		select {
		case jobs <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(jobs)
	wg.Wait()
	return context.Cause(ctx)
}

// noRetry lists answers that would be the same next time.
var noRetry = []int{400, 401, 404, 413, 507}

func (u *upload) sendChunk(ctx context.Context, index int, buf []byte) error {
	off := int64(index) * u.st.ChunkSize
	want := min(u.st.ChunkSize, u.st.Size-off)
	if index < 0 || want <= 0 {
		return errors.New("主機的回應不正確")
	}
	b := buf[:want]
	if n, err := u.f.ReadAt(b, off); int64(n) < want {
		if err == io.EOF {
			return errors.New("檔案在傳送途中被修改")
		}
		return err
	}
	hdr := map[string]string{
		"Content-Type":  "application/octet-stream",
		"X-Chunk-CRC32": fmt.Sprintf("%08x", crc32.ChecksumIEEE(b)),
	}
	path := fmt.Sprintf("/api/uploads/%s/chunks/%d", u.st.ID, index)
	wait := u.c.retryBase
	for try := 0; ; try++ {
		cctx, cancel := context.WithTimeout(ctx, chunkTimeout)
		err := u.c.do(cctx, "PUT", path, bytes.NewReader(b), hdr, nil)
		cancel()
		if err == nil {
			u.add(want)
			return nil
		}
		var api *APIError
		if ctx.Err() != nil || try >= maxRetries || errors.As(err, &api) && slices.Contains(noRetry, api.Status) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait = min(2*wait, maxBackoff)
	}
}
