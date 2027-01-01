package main

import (
	"encoding/binary"
	"sync"
	"time"
)

// Pad is a Switch controller state in HORI wired-pad layout.
type Pad struct {
	Buttons uint16
	Hat     byte
	Axes    [4]byte // LX LY RX RY, 128 = centre
}

var neutral = Pad{Hat: 8, Axes: [4]byte{128, 128, 128, 128}}

const (
	inputStale = 400 * time.Millisecond // release everything if a screen goes silent
	inputLen   = 13
)

type source struct {
	seq     uint32
	at      time.Time
	buttons uint16
	dpad    byte // up=1 right=2 down=4 left=8
	axes    [4]byte
}

// PadHub merges input from the play screen and the bottom-screen deck.
type PadHub struct {
	mu   sync.Mutex
	src  map[any]*source
	wake chan struct{}
}

func newPadHub() *PadHub { return &PadHub{src: map[any]*source{}, wake: make(chan struct{}, 1)} }

// packet: 'I' seq:u32 buttons:u16 dpad:u8 lx ly rx ry (little endian), 13 bytes with a zero pad byte.
func (h *PadHub) packet(from any, p []byte) {
	if len(p) != inputLen || p[0] != 'I' {
		return
	}
	seq := binary.LittleEndian.Uint32(p[1:])
	h.mu.Lock()
	s := h.src[from]
	if s == nil {
		s = &source{seq: seq - 1}
		h.src[from] = s
	}
	if int32(seq-s.seq) <= 0 { // late or duplicate
		h.mu.Unlock()
		return
	}
	s.seq, s.at = seq, time.Now()
	s.buttons, s.dpad = binary.LittleEndian.Uint16(p[5:])&0x3fff, p[7]&15
	copy(s.axes[:], p[8:12])
	h.mu.Unlock()
	h.nudge()
}

func (h *PadHub) nudge() {
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

func (h *PadHub) state() Pad {
	h.mu.Lock()
	defer h.mu.Unlock()
	out, dpad := neutral, byte(0)
	for k, s := range h.src {
		age := time.Since(s.at)
		if age > inputStale {
			if age > 30*time.Second {
				delete(h.src, k)
			}
			continue
		}
		out.Buttons |= s.buttons
		dpad |= s.dpad
		for i := 0; i < 4; i += 2 {
			if deflection(s.axes[i:]) > deflection(out.Axes[i:]) {
				out.Axes[i], out.Axes[i+1] = s.axes[i], s.axes[i+1]
			}
		}
	}
	out.Hat = hat(dpad)
	return out
}

func deflection(a []byte) int {
	x, y := int(a[0])-128, int(a[1])-128
	return x*x + y*y
}

func hat(d byte) byte {
	if d&5 == 5 {
		d &^= 5
	}
	if d&10 == 10 {
		d &^= 10
	}
	switch d {
	case 1:
		return 0
	case 3:
		return 1
	case 2:
		return 2
	case 6:
		return 3
	case 4:
		return 4
	case 12:
		return 5
	case 8:
		return 6
	case 9:
		return 7
	}
	return 8
}
