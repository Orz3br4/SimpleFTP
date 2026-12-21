// Package hub tracks the devices that have the web page open and pushes
// events to them: who is online, files added to the shared folder, and
// device-to-device transfers.
//
// The hub knows nothing about WebSockets: each connection is a Client with a
// channel of encoded messages, which the server writes to the socket.
package hub

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"sync"
	"time"
)

const (
	// offlineGrace keeps a device listed for a moment after its last
	// connection drops, so a page reload or a brief Wi-Fi hiccup does not make
	// it vanish and reappear for everyone else.
	offlineGrace = 8 * time.Second
	// sendBuffer is how many messages may wait for a slow client before it is dropped.
	sendBuffer = 256
)

var ErrBadKey = errors.New("invalid device key")

// Device is a browser that has the page open (all tabs of one browser are one device).
type Device struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type device struct {
	Device
	custom  bool // name chosen by the user, not guessed
	clients map[*Client]struct{}
	offline *time.Timer
}

// Client is one connection of a device.
type Client struct {
	dev    *device
	send   chan []byte
	closed bool // send is closed; guarded by Hub.mu
}

// Messages returns the encoded events to deliver. It is closed when the hub
// drops the client (it fell too far behind, or the hub closed).
func (c *Client) Messages() <-chan []byte { return c.send }

// DeviceID returns the device's ID.
func (c *Client) DeviceID() string { return c.dev.ID }

// Hub is safe for concurrent use.
type Hub struct {
	mu        sync.Mutex
	devices   map[string]*device
	transfers map[string]*transfer

	// OnEnd is called (without locks held) when a transfer reaches a final
	// state: done, declined, cancelled or expired.
	OnEnd func(id string, state State)
	// OnRemove is called (without locks held) when a finished transfer is
	// forgotten, a while after it ended; its temporary files can go.
	OnRemove func(id string)

	now  func() time.Time
	stop chan struct{}
	once sync.Once
}

// New returns a hub; its janitor runs until Close.
func New() *Hub {
	h := &Hub{
		devices:   map[string]*device{},
		transfers: map[string]*transfer{},
		now:       time.Now,
		stop:      make(chan struct{}),
	}
	go h.janitor()
	return h
}

// Close stops the janitor and disconnects every client.
func (h *Hub) Close() {
	h.once.Do(func() {
		close(h.stop)
		h.mu.Lock()
		for _, d := range h.devices {
			for c := range d.clients {
				h.dropLocked(c)
			}
		}
		h.mu.Unlock()
	})
}

func (h *Hub) janitor() {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-h.stop:
			return
		case <-t.C:
			h.Sweep()
		}
	}
}

// ValidKey reports whether key looks like a device key the page generates:
// 16 to 64 URL-safe characters.
func ValidKey(key string) bool {
	if len(key) < 16 || len(key) > 64 {
		return false
	}
	for _, c := range key {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// DeviceID maps a device's secret key to its public ID. The key never leaves
// the device and the hub, so other devices cannot act as this one.
func DeviceID(key string) string {
	sum := sha256.Sum256([]byte("simpleftp-device:" + key))
	return hex.EncodeToString(sum[:8])
}

// Hello is what a page sends right after connecting.
type Hello struct {
	Key   string `json:"key"`
	Name  string `json:"name"`  // the name the user picked earlier, if any
	Touch bool   `json:"touch"` // has a touch screen (tells iPads from Macs)
}

// Join registers a connection. The device is created on its first
// connection; later ones (other tabs, reconnects) share it.
func (h *Hub) Join(hello Hello, userAgent string) (*Client, error) {
	if !ValidKey(hello.Key) {
		return nil, ErrBadKey
	}
	id := DeviceID(hello.Key)
	h.mu.Lock()
	defer h.mu.Unlock()

	d := h.devices[id]
	listChanged := false
	if d == nil {
		guess, kind := GuessName(userAgent, hello.Touch)
		d = &device{Device: Device{ID: id, Name: guess, Kind: kind}, clients: map[*Client]struct{}{}}
		h.devices[id] = d
		if n := CleanName(hello.Name); n != "" {
			d.Name, d.custom = n, true
		} else {
			d.Name = h.uniqueNameLocked(d, guess)
		}
		listChanged = true
		log.Printf("[裝置] %s 上線", d.Name)
	} else {
		if d.offline != nil {
			d.offline.Stop()
			d.offline = nil
		}
		if hello.Name != "" && h.setNameLocked(d, hello.Name) {
			listChanged = true
		}
	}
	c := &Client{dev: d, send: make(chan []byte, sendBuffer)}
	d.clients[c] = struct{}{}

	h.sendLocked(c, map[string]any{
		"type":      "welcome",
		"you":       d.Device,
		"devices":   h.deviceListLocked(),
		"transfers": h.transfersForLocked(id),
	})
	if listChanged {
		// The welcome already told this connection.
		h.broadcastExceptLocked(c, map[string]any{"type": "devices", "devices": h.deviceListLocked()})
	}
	return c, nil
}

// Leave unregisters a connection. A device with no connections left goes
// offline after a short grace period.
func (h *Hub) Leave(c *Client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	d := c.dev
	if _, ok := d.clients[c]; !ok {
		return
	}
	delete(d.clients, c)
	if !c.closed {
		c.closed = true
		close(c.send)
	}
	if len(d.clients) > 0 || h.devices[d.ID] != d {
		return
	}
	d.offline = time.AfterFunc(offlineGrace, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if len(d.clients) > 0 || h.devices[d.ID] != d {
			return
		}
		delete(h.devices, d.ID)
		log.Printf("[裝置] %s 離線", d.Name)
		h.broadcastDevicesLocked()
	})
}

// Rename sets the device's name, as chosen by its user.
func (h *Hub) Rename(c *Client, name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.devices[c.dev.ID] != c.dev {
		return
	}
	if h.setNameLocked(c.dev, name) {
		for cl := range c.dev.clients {
			h.sendLocked(cl, map[string]any{"type": "you", "you": c.dev.Device})
		}
		h.broadcastDevicesLocked()
	}
}

// setNameLocked applies a user chosen name; it reports whether the name changed.
func (h *Hub) setNameLocked(d *device, name string) bool {
	name = CleanName(name)
	if name == "" || (name == d.Name && d.custom) {
		return false
	}
	changed := name != d.Name
	d.Name, d.custom = name, true
	return changed
}

// uniqueNameLocked appends " 2", " 3"... to a guessed name that another
// online device already uses, e.g. two iPhones.
func (h *Hub) uniqueNameLocked(self *device, base string) string {
	taken := map[string]bool{}
	for _, d := range h.devices {
		if d != self {
			taken[d.Name] = true
		}
	}
	name := base
	for i := 2; taken[name]; i++ {
		name = fmt.Sprintf("%s %d", base, i)
	}
	return name
}

// Online reports whether the device is connected (or within its grace period).
func (h *Hub) Online(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.devices[id] != nil
}

// Name returns an online device's name, or "".
func (h *Hub) Name(id string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if d := h.devices[id]; d != nil {
		return d.Name
	}
	return ""
}

// Devices lists the online devices, sorted by name.
func (h *Hub) Devices() []Device {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.deviceListLocked()
}

func (h *Hub) deviceListLocked() []Device {
	list := make([]Device, 0, len(h.devices))
	for _, d := range h.devices {
		list = append(list, d.Device)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Name != list[j].Name {
			return list[i].Name < list[j].Name
		}
		return list[i].ID < list[j].ID
	})
	return list
}

func (h *Hub) broadcastDevicesLocked() {
	h.broadcastLocked(map[string]any{"type": "devices", "devices": h.deviceListLocked()})
}

// Reply sends a message to one client only.
func (h *Hub) Reply(c *Client, msg any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sendLocked(c, msg)
}

// Broadcast sends an event to every connected client.
func (h *Hub) Broadcast(msg any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.broadcastLocked(msg)
}

// FilesChanged tells everyone that the shared folder dir ("" for the top)
// changed, so they refresh their listing. by is the device that made the
// change, if known.
func (h *Hub) FilesChanged(dir, name, by string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	msg := map[string]any{"type": "files_changed", "path": dir, "name": name}
	if d := h.devices[by]; d != nil {
		msg["by"] = d.ID
		msg["byName"] = d.Name
	}
	h.broadcastLocked(msg)
}

func (h *Hub) broadcastLocked(msg any) { h.broadcastExceptLocked(nil, msg) }

func (h *Hub) broadcastExceptLocked(skip *Client, msg any) {
	data, err := json.Marshal(msg)
	if err != nil {
		return
	}
	for _, d := range h.devices {
		for c := range d.clients {
			if c != skip {
				h.deliverLocked(c, data)
			}
		}
	}
}

func (h *Hub) sendToDeviceLocked(id string, msg any) {
	d := h.devices[id]
	if d == nil {
		return
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return
	}
	for c := range d.clients {
		h.deliverLocked(c, data)
	}
}

func (h *Hub) sendLocked(c *Client, msg any) {
	if data, err := json.Marshal(msg); err == nil {
		h.deliverLocked(c, data)
	}
}

// deliverLocked never blocks: a client whose buffer is full is dropped, and
// its page reconnects and gets a fresh welcome.
func (h *Hub) deliverLocked(c *Client, data []byte) {
	if c.closed {
		return
	}
	select {
	case c.send <- data:
	default:
		h.dropLocked(c)
	}
}

func (h *Hub) dropLocked(c *Client) {
	if !c.closed {
		c.closed = true
		close(c.send)
	}
}
