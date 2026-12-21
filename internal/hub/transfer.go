package hub

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"log"
	"time"
)

// Device-to-device transfers, relayed by the host:
//
//	sender: Create ──► receiver: Accept / Decline
//	sender uploads each file (Progress, FileReady) ──► receiver downloads it (Delivered)
//	all files delivered ──► done
//
// Either side may Cancel until the transfer is over. The hub only keeps the
// state and tells both sides about every change; the server stores the files.

// State of a transfer.
type State string

const (
	Pending   State = "pending"  // waiting for the receiver to answer
	Accepted  State = "accepted" // the sender is uploading, the receiver downloading
	Done      State = "done"     // every file was downloaded
	Declined  State = "declined"
	Cancelled State = "cancelled"
	Expired   State = "expired"
)

// Final reports whether nothing more will happen to a transfer in state s.
func (s State) Final() bool { return s != Pending && s != Accepted }

const (
	// MaxFiles is the most files one transfer may carry.
	MaxFiles = 1000
	// maxActivePerDevice caps unfinished transfers a device may have started.
	maxActivePerDevice = 20
	// pendingTTL is how long the receiver has to answer.
	pendingTTL = 30 * time.Minute
	// stallTTL expires an accepted transfer whose upload stopped making progress.
	stallTTL = time.Hour
	// unclaimedTTL expires files that were uploaded but never downloaded.
	unclaimedTTL = 24 * time.Hour
	// lingerTTL keeps a finished transfer around, so both pages can show how it ended.
	lingerTTL = 2 * time.Minute
	// progressEvery throttles progress events.
	progressEvery = 300 * time.Millisecond
)

var (
	ErrNoDevice   = errors.New("device not online")
	ErrSelf       = errors.New("cannot send to yourself")
	ErrNoTransfer = errors.New("transfer not found")
	ErrForbidden  = errors.New("not your transfer")
	ErrState      = errors.New("transfer is not in a state that allows this")
	ErrTooMany    = errors.New("too many transfers in progress")
	ErrBadFiles   = errors.New("bad file list")
)

// FileSpec describes a file the sender wants to send.
type FileSpec struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

type tfile struct {
	FileSpec
	received  int64
	ready     bool
	delivered bool
	stored    string // file name in the transfer's folder, once uploaded
}

type transfer struct {
	id    string
	token string // lets the receiver, and only the receiver, download
	from  Device
	to    Device
	files []tfile
	state State

	created, updated, ended time.Time

	lastProgress time.Time
	flushPending bool
}

// FileView is one file of a transfer, as the pages see it.
type FileView struct {
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Received  int64  `json:"received"`
	Ready     bool   `json:"ready"`
	Delivered bool   `json:"delivered"`
}

// TransferView is a transfer as one of its two devices sees it.
type TransferView struct {
	ID        string     `json:"id"`
	From      Device     `json:"from"`
	To        Device     `json:"to"`
	State     State      `json:"state"`
	Files     []FileView `json:"files"`
	TotalSize int64      `json:"totalSize"`
	Received  int64      `json:"received"`
	Created   time.Time  `json:"created"`
	// Token is only given to the receiver; it is needed to download.
	Token string `json:"token,omitempty"`
}

func (h *Hub) viewLocked(t *transfer, forID string) TransferView {
	v := TransferView{ID: t.id, From: t.from, To: t.to, State: t.state, Created: t.created}
	// Show current names if a device was renamed since.
	if d := h.devices[t.from.ID]; d != nil {
		v.From = d.Device
	}
	if d := h.devices[t.to.ID]; d != nil {
		v.To = d.Device
	}
	v.Files = make([]FileView, len(t.files))
	for i, f := range t.files {
		v.Files[i] = FileView{Name: f.Name, Size: f.Size, Received: f.received, Ready: f.ready, Delivered: f.delivered}
		v.TotalSize += f.Size
		v.Received += f.received
	}
	if forID == t.to.ID {
		v.Token = t.token
	}
	return v
}

func (h *Hub) transfersForLocked(id string) []TransferView {
	list := []TransferView{}
	for _, t := range h.transfers {
		if t.from.ID == id || t.to.ID == id {
			list = append(list, h.viewLocked(t, id))
		}
	}
	return list
}

// notifyLocked sends the transfer's new state to both of its devices.
func (h *Hub) notifyLocked(t *transfer) {
	h.sendToDeviceLocked(t.from.ID, map[string]any{"type": "transfer", "transfer": h.viewLocked(t, t.from.ID)})
	h.sendToDeviceLocked(t.to.ID, map[string]any{"type": "transfer", "transfer": h.viewLocked(t, t.to.ID)})
	t.lastProgress = h.now()
}

// endLocked moves t to a final state and returns a function that reports
// it to OnEnd; call that after unlocking.
func (h *Hub) endLocked(t *transfer, s State) func() {
	t.state = s
	t.ended = h.now()
	t.updated = t.ended
	h.notifyLocked(t)
	id := t.id
	return func() {
		if h.OnEnd != nil {
			h.OnEnd(id, s)
		}
	}
}

// CreateTransfer starts a transfer from one online device to another and
// asks the receiver to accept it. File names should already be sanitized.
func (h *Hub) CreateTransfer(fromID, toID string, files []FileSpec) (TransferView, error) {
	if len(files) == 0 || len(files) > MaxFiles {
		return TransferView{}, ErrBadFiles
	}
	for _, f := range files {
		if f.Name == "" || f.Size < 0 {
			return TransferView{}, ErrBadFiles
		}
	}
	if fromID == toID {
		return TransferView{}, ErrSelf
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	from, to := h.devices[fromID], h.devices[toID]
	if from == nil || to == nil {
		return TransferView{}, ErrNoDevice
	}
	active := 0
	for _, t := range h.transfers {
		if t.from.ID == fromID && !t.state.Final() {
			active++
		}
	}
	if active >= maxActivePerDevice {
		return TransferView{}, ErrTooMany
	}

	now := h.now()
	t := &transfer{
		id: randomHex(16), token: randomHex(16),
		from: from.Device, to: to.Device,
		state: Pending, created: now, updated: now,
	}
	t.files = make([]tfile, len(files))
	for i, f := range files {
		t.files[i] = tfile{FileSpec: f}
	}
	h.transfers[t.id] = t
	h.notifyLocked(t)
	log.Printf("[傳送] %s → %s：%d 個檔案，等待接受", from.Name, to.Name, len(files))
	return h.viewLocked(t, fromID), nil
}

func (h *Hub) getLocked(id string) (*transfer, error) {
	t := h.transfers[id]
	if t == nil {
		return nil, ErrNoTransfer
	}
	return t, nil
}

// Respond records the receiver's answer to a pending transfer.
func (h *Hub) Respond(id, deviceID string, accept bool) (TransferView, error) {
	h.mu.Lock()
	t, err := h.getLocked(id)
	if err != nil {
		h.mu.Unlock()
		return TransferView{}, err
	}
	if t.to.ID != deviceID {
		h.mu.Unlock()
		return TransferView{}, ErrForbidden
	}
	if t.state != Pending {
		h.mu.Unlock()
		return TransferView{}, ErrState
	}
	var after func()
	if accept {
		t.state = Accepted
		t.updated = h.now()
		h.notifyLocked(t)
		log.Printf("[傳送] %s 接受了來自 %s 的檔案", t.to.Name, t.from.Name)
	} else {
		after = h.endLocked(t, Declined)
		log.Printf("[傳送] %s 拒絕了來自 %s 的檔案", t.to.Name, t.from.Name)
	}
	v := h.viewLocked(t, deviceID)
	h.mu.Unlock()
	if after != nil {
		after()
	}
	return v, nil
}

// Cancel stops an unfinished transfer; either device may do so.
func (h *Hub) Cancel(id, deviceID string) (TransferView, error) {
	h.mu.Lock()
	t, err := h.getLocked(id)
	if err != nil {
		h.mu.Unlock()
		return TransferView{}, err
	}
	if t.from.ID != deviceID && t.to.ID != deviceID {
		h.mu.Unlock()
		return TransferView{}, ErrForbidden
	}
	if t.state.Final() {
		h.mu.Unlock()
		return TransferView{}, ErrState
	}
	after := h.endLocked(t, Cancelled)
	v := h.viewLocked(t, deviceID)
	h.mu.Unlock()
	after()
	log.Printf("[傳送] %s → %s 已取消", t.from.Name, t.to.Name)
	return v, nil
}

// UploadSpec checks that deviceID may upload file index of transfer id now,
// and returns that file's name and size.
func (h *Hub) UploadSpec(id, deviceID string, index int) (FileSpec, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	t, err := h.getLocked(id)
	if err != nil {
		return FileSpec{}, err
	}
	if t.from.ID != deviceID {
		return FileSpec{}, ErrForbidden
	}
	if t.state != Accepted {
		return FileSpec{}, ErrState
	}
	if index < 0 || index >= len(t.files) {
		return FileSpec{}, ErrBadFiles
	}
	if t.files[index].ready {
		return FileSpec{}, ErrState
	}
	t.updated = h.now()
	return t.files[index].FileSpec, nil
}

// Progress records how many bytes of a file the host has received.
// Events are throttled, so this is cheap to call for every chunk.
func (h *Hub) Progress(id string, index int, received int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.transfers[id]
	if t == nil || t.state != Accepted || index < 0 || index >= len(t.files) || t.files[index].ready {
		return
	}
	t.files[index].received = min(max(received, 0), t.files[index].Size)
	t.updated = h.now()
	if h.now().Sub(t.lastProgress) >= progressEvery {
		h.notifyLocked(t)
		return
	}
	if !t.flushPending {
		t.flushPending = true
		time.AfterFunc(progressEvery, func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			t.flushPending = false
			if h.transfers[t.id] == t && t.state == Accepted {
				h.notifyLocked(t)
			}
		})
	}
}

// FileReady records that a file is completely on the host, stored under
// the given name in the transfer's folder, and tells the receiver.
func (h *Hub) FileReady(id string, index int, stored string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.transfers[id]
	if t == nil {
		return ErrNoTransfer
	}
	if t.state != Accepted {
		return ErrState
	}
	if index < 0 || index >= len(t.files) {
		return ErrBadFiles
	}
	f := &t.files[index]
	f.ready, f.received, f.stored = true, f.Size, stored
	t.updated = h.now()
	h.notifyLocked(t)
	return nil
}

// Download checks the receiver's token and returns the stored name of a
// ready file and the name to save it as.
func (h *Hub) Download(id string, index int, token string) (stored, name string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.transfers[id]
	if t == nil {
		return "", "", ErrNoTransfer
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(t.token)) != 1 {
		return "", "", ErrForbidden
	}
	if index < 0 || index >= len(t.files) || !t.files[index].ready {
		return "", "", ErrState
	}
	if t.state != Accepted && t.state != Done {
		return "", "", ErrState
	}
	return t.files[index].stored, t.files[index].Name, nil
}

// Delivered records that the receiver downloaded a file completely. Once
// every file is delivered the transfer is done.
func (h *Hub) Delivered(id string, index int) {
	h.mu.Lock()
	t := h.transfers[id]
	if t == nil || index < 0 || index >= len(t.files) || !t.files[index].ready || t.files[index].delivered {
		h.mu.Unlock()
		return
	}
	t.files[index].delivered = true
	t.updated = h.now()
	all := true
	for _, f := range t.files {
		all = all && f.delivered
	}
	var after func()
	if all && t.state == Accepted {
		after = h.endLocked(t, Done)
		log.Printf("[傳送] %s → %s 完成（%d 個檔案）", t.from.Name, t.to.Name, len(t.files))
	} else {
		h.notifyLocked(t)
	}
	h.mu.Unlock()
	if after != nil {
		after()
	}
}

// Sweep expires transfers nobody acts on and forgets finished ones. The
// janitor runs it periodically.
func (h *Hub) Sweep() {
	h.mu.Lock()
	now := h.now()
	var after []func()
	var removed []string
	for id, t := range h.transfers {
		idle := now.Sub(t.updated)
		switch {
		case t.state == Pending && idle > pendingTTL:
			after = append(after, h.endLocked(t, Expired))
		case t.state == Accepted:
			allReady := true
			for _, f := range t.files {
				allReady = allReady && f.ready
			}
			if (allReady && idle > unclaimedTTL) || (!allReady && idle > stallTTL) {
				after = append(after, h.endLocked(t, Expired))
			}
		case t.state.Final() && now.Sub(t.ended) > lingerTTL:
			delete(h.transfers, id)
			removed = append(removed, id)
		}
	}
	h.mu.Unlock()
	for _, f := range after {
		f()
	}
	if h.OnRemove != nil {
		for _, id := range removed {
			h.OnRemove(id)
		}
	}
}

// ValidTransferID reports whether id has the form of a transfer ID.
func ValidTransferID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}
