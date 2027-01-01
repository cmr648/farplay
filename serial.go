package main

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
)

type port interface {
	Write([]byte) (int, error)
	Read([]byte) (int, error) // must return promptly, n=0 when nothing is waiting
	Close() error
}

// Link keeps the ESP32 connected and streams the merged pad state to it.
type Link struct {
	cfg    *Config
	hub    *PadHub
	mu     sync.Mutex
	status string
	ok     bool
	usb    bool
	reopen chan struct{}

	inUse     bool
	holdUntil time.Time
}

func newLink(c *Config, h *PadHub) *Link {
	return &Link{cfg: c, hub: h, status: idleStatus, reopen: make(chan struct{}, 1)}
}

func (l *Link) set(ok, usb bool, f string, a ...any) {
	s := fmt.Sprintf(f, a...)
	l.mu.Lock()
	changed := s != l.status
	l.ok, l.usb, l.status = ok, usb, s
	l.mu.Unlock()
	if changed {
		log.Print("Controller: ", s)
	}
}

func (l *Link) get() (bool, bool, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ok, l.usb, l.status
}

func (l *Link) restart() {
	select {
	case l.reopen <- struct{}{}:
	default:
	}
}

func crc8(b []byte) byte {
	c := byte(0)
	for _, x := range b {
		c ^= x
		for range 8 {
			if c&0x80 != 0 {
				c = c<<1 ^ 7
			} else {
				c <<= 1
			}
		}
	}
	return c
}

// frame: A5 5A type buttonsLo buttonsHi hat lx ly rx ry crc8(type..ry)
func frame(typ byte, p Pad) []byte {
	b := []byte{0xA5, 0x5A, typ, byte(p.Buttons), byte(p.Buttons >> 8), p.Hat, p.Axes[0], p.Axes[1], p.Axes[2], p.Axes[3], 0}
	b[10] = crc8(b[2:10])
	return b
}

const (
	frameInput = 1
	frameHello = 2
)

// board is one way of talking to an ESP32, depending on its firmware.
type board interface {
	// update sends st if needed. fresh is true when st differs from the last call.
	update(st Pad, fresh bool, now time.Time) error
	receive(b []byte, now time.Time) error
	// status reports whether the board answers, whether the Switch accepted it, and any advice.
	status(now time.Time) (alive, accepted bool, advice string)
	release() error
	name() string
}

func (l *Link) run() {
	for {
		if !l.wanted() {
			l.set(false, false, idleStatus)
			select {
			case <-l.reopen:
			case <-time.After(250 * time.Millisecond):
			}
			continue
		}
		name := l.cfg.settings().Serial
		switch name {
		case "none":
			l.set(false, false, "Turned off in settings")
		case "", "auto":
			ports := listSerial()
			found, busy := false, ""
			for _, p := range ports {
				ok, err := l.session(p)
				if ok {
					found = true
					break
				}
				if errors.Is(err, errPortBusy) {
					busy = p
				}
			}
			switch {
			case found:
			case busy != "":
				l.set(false, false, "No ESP32 found. %s is %v", busy, errPortBusy)
			default:
				l.set(false, false, "No ESP32 found (%d COM ports checked)", len(ports))
			}
		default:
			if ok, err := l.session(name); err != nil {
				l.set(false, false, "Can't open %s: %v", name, err)
			} else if !ok {
				l.set(false, false, "%s opened, but no Farplay or Pokémon Automation firmware answered", name)
			}
		}
		select {
		case <-l.reopen:
		case <-time.After(time.Second):
		}
	}
}

const idleStatus = "Idle. The ESP32 is free for other programs until you press Play"

var errPortBusy = errors.New("in use by another program. Close Pokémon Automation or the Arduino IDE")

// hold keeps the COM port open for a while, e.g. while the setup page checks it.
func (l *Link) hold(d time.Duration) {
	l.mu.Lock()
	l.holdUntil = time.Now().Add(d)
	l.mu.Unlock()
	l.hub.nudge()
}

func (l *Link) use(on bool) {
	l.mu.Lock()
	if l.inUse && !on {
		l.holdUntil = time.Now().Add(5 * time.Second) // ride out a quick reconnect
	}
	l.inUse = on
	l.mu.Unlock()
	l.hub.nudge()
}

// letGo closes the COM port and waits for it, before another copy of Farplay takes over.
func (l *Link) letGo() {
	l.mu.Lock()
	l.inUse, l.holdUntil = false, time.Time{}
	l.mu.Unlock()
	l.hub.nudge()
	time.Sleep(300 * time.Millisecond)
}

func (l *Link) wanted() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.inUse || time.Now().Before(l.holdUntil)
}

// session detects the firmware on one port and runs it until it is lost or no longer
// needed. It returns false if nothing answered.
func (l *Link) session(name string) (bool, error) {
	// Pokémon Automation firmware answers within milliseconds, so it goes first.
	for _, try := range []struct {
		baud    int
		make    func(port) board
		timeout time.Duration
	}{
		{921600, newPABoard, 400 * time.Millisecond},
		{921600, newFarplayBoard, 900 * time.Millisecond},
		{115200, newPABoard, 400 * time.Millisecond},
	} {
		p, err := openSerial(name, try.baud)
		if err != nil {
			return false, err
		}
		ok := l.drive(name, p, try.make(p), try.timeout)
		p.Close()
		if ok {
			return true, nil
		}
	}
	return false, nil
}

func (l *Link) drive(name string, p port, b board, timeout time.Duration) bool {
	buf := make([]byte, 2048)
	start, last, answered := time.Now(), neutral, false
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-l.hub.wake:
		case <-tick.C:
		case <-l.reopen:
			b.release()
			return true
		}
		now := time.Now()
		n, err := p.Read(buf)
		if err == nil && n > 0 {
			err = b.receive(buf[:n], now)
		}
		if err == nil {
			st := l.hub.state()
			err = b.update(st, st != last, now)
			last = st
		}
		if err != nil {
			l.set(false, false, "%s on %s: %v", b.name(), name, err)
			alive, _, _ := b.status(now)
			return answered || alive
		}
		alive, accepted, advice := b.status(now)
		switch {
		case alive && accepted:
			l.set(true, true, "Ready on %s (%s)", name, b.name())
		case alive && advice != "":
			l.set(true, false, "%s", advice)
		case alive:
			l.set(true, false, "ESP32 found on %s (%s), but the Switch hasn't accepted it yet", name, b.name())
		case answered:
			l.set(false, false, "ESP32 on %s stopped answering", name)
			return true
		case now.Sub(start) > timeout:
			return false
		}
		answered = answered || alive
		if answered && !l.wanted() {
			b.release()
			return true
		}
	}
}

// farplayBoard speaks to Farplay's own firmware.
type farplayBoard struct {
	p                               port
	line                            strings.Builder
	lastReply, lastHello, lastWrite time.Time
	accepted                        bool
}

func newFarplayBoard(p port) board { return &farplayBoard{p: p} }

func (b *farplayBoard) name() string { return "Farplay firmware" }

func (b *farplayBoard) release() error {
	_, err := b.p.Write(frame(frameInput, neutral))
	return err
}

func (b *farplayBoard) update(st Pad, fresh bool, now time.Time) error {
	if !b.lastReply.IsZero() && (fresh || now.Sub(b.lastWrite) > 20*time.Millisecond) {
		b.lastWrite = now
		if _, err := b.p.Write(frame(frameInput, st)); err != nil {
			return err
		}
	}
	if now.Sub(b.lastHello) > 300*time.Millisecond {
		b.lastHello = now
		if _, err := b.p.Write(frame(frameHello, neutral)); err != nil {
			return err
		}
	}
	return nil
}

func (b *farplayBoard) receive(data []byte, now time.Time) error {
	for _, c := range data {
		if c != '\n' {
			if b.line.Len() < 64 {
				b.line.WriteByte(c)
			}
			continue
		}
		if f := strings.Fields(b.line.String()); len(f) >= 3 && f[len(f)-3] == "FARPLAY" {
			b.lastReply, b.accepted = now, f[len(f)-1] == "1"
		}
		b.line.Reset()
	}
	return nil
}

func (b *farplayBoard) status(now time.Time) (bool, bool, string) {
	return !b.lastReply.IsZero() && now.Sub(b.lastReply) < 3*time.Second, b.accepted, ""
}
