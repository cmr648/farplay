package main

// Driver for Pokémon Automation's "PABotBase2" microcontroller firmware, so one board
// works with both programs without reflashing. Implemented from the protocol headers in
// github.com/PokemonAutomation/Arduino-Source (MIT licence, see THIRD_PARTY.md).
//
// There are two layers: small CRC-checked packets with acks and retransmits, which carry
// a byte stream, and messages inside that stream.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"math/rand/v2"
	"time"
)

const (
	paMagic      = 0x81
	paRetransmit = 0x80

	pkReset, pkResetAck     = 0x01, 0x41
	pkVersion, pkVersionAck = 0x02, 0x42
	pkData, pkDataAck       = 0x12, 0x52

	msgRet, msgRetU32, msgRetData, msgRetU32Data = 0x11, 0x12, 0x13, 0x14
	msgProtocol, msgGetMode, msgSetMode          = 0x20, 0x32, 0x33
	msgStatus                                    = 0x31
	msgCancel, msgReplaceNext                    = 0x41, 0x42
	msgWiredState, msgUSBDisallowed, msgProState = 0x90, 0x95, 0x97

	modeWired, modeWired2, modePro, modeProWireless = 0x1000, 0x1010, 0x1100, 0x1180

	paPacketProtocol, paMessageProtocol = 20260618, 20260618 // versions / 100

	paResend  = 60 * time.Millisecond
	paRefresh = 100 * time.Millisecond
	paHoldMs  = 400 // the board lets go by itself if refreshes stop arriving
	paWindow  = 6   // beyond this many unacknowledged packets, wait and send only the newest state
)

type paPacket struct {
	seq    byte
	op     byte
	body   []byte
	sentAt time.Time
	tries  int
}

type paBoard struct {
	p       port
	session uint32
	rx      []byte

	seq     byte
	offset  uint16
	unacked []*paPacket

	rseq     byte
	early    map[byte][]byte
	msgs     []byte
	lastRx   time.Time
	stage    int // 0 resetting, 1 checking version, 2 reading mode, 3 running
	reqID    byte
	mode     uint32
	modeSet  time.Time
	askAgain time.Time

	cmdID      byte
	dirty      bool
	state      Pad
	lastState  time.Time
	lastPoll   time.Time
	accepted   bool
	usbBlocked time.Time
}

func newPABoard(p port) board {
	return &paBoard{p: p, session: rand.Uint32(), early: map[byte][]byte{}, state: neutral}
}

func (b *paBoard) name() string { return "Pokémon Automation firmware" }

// rawCRC is CRC32C without the usual inversions.
func rawCRC(seed uint32, p []byte) uint32 { return ^crc32.Update(^seed, castagnoli, p) }

func (b *paBoard) transmit(seq, op byte, body []byte) error {
	seed := b.session
	if op&^paRetransmit == pkReset {
		// The firmware only recognises a reset by its plain opcode when checking the CRC.
		op, seed = pkReset, 0xffffffff
	}
	m := append([]byte{paMagic, seq, byte(len(body) + 8), op}, body...)
	m = binary.LittleEndian.AppendUint32(m, rawCRC(seed, m))
	_, err := b.p.Write(m)
	return err
}

func (b *paBoard) sendReliable(op byte, body []byte, now time.Time) error {
	k := &paPacket{seq: b.seq, op: op, body: body, sentAt: now}
	b.seq++
	b.unacked = append(b.unacked, k)
	return b.transmit(k.seq, op, body)
}

func (b *paBoard) sendMessages(now time.Time, msgs ...[]byte) error {
	body := binary.LittleEndian.AppendUint16(nil, b.offset)
	for _, m := range msgs {
		body = append(body, m...)
	}
	b.offset += uint16(len(body) - 2)
	return b.sendReliable(pkData, body, now)
}

func paMessage(op, id byte, body ...byte) []byte {
	n := len(body) + 4
	return append([]byte{byte(n), byte(n >> 8), op, id}, body...)
}

func (b *paBoard) request(now time.Time, op byte) error {
	b.reqID++
	return b.sendMessages(now, paMessage(op, b.reqID))
}

func (b *paBoard) update(st Pad, fresh bool, now time.Time) error {
	if b.seq == 0 && len(b.unacked) == 0 {
		return b.sendReliable(pkReset, binary.LittleEndian.AppendUint32(nil, b.session), now)
	}
	for _, k := range b.unacked {
		if now.Sub(k.sentAt) > paResend {
			k.sentAt = now
			if k.tries++; k.tries > 40 {
				return errors.New("stopped answering")
			}
			if err := b.transmit(k.seq, k.op|paRetransmit, k.body); err != nil {
				return err
			}
			break
		}
	}
	if fresh {
		b.dirty = true
	}
	b.state = st
	if b.stage == 2 && !b.askAgain.IsZero() && now.After(b.askAgain) {
		b.askAgain = time.Time{}
		return b.request(now, msgGetMode)
	}
	if b.stage < 3 || len(b.unacked) >= paWindow {
		return nil
	}
	if now.Sub(b.lastPoll) > 400*time.Millisecond {
		b.lastPoll = now
		return b.request(now, msgStatus)
	}
	if !b.dirty && (st == neutral || now.Sub(b.lastState) < paRefresh) {
		return nil
	}
	b.dirty, b.lastState = false, now
	if st == neutral {
		return b.sendMessages(now, paMessage(msgCancel, 0))
	}
	return b.sendMessages(now, paMessage(msgReplaceNext, 0), b.command(st))
}

func (b *paBoard) command(st Pad) []byte {
	b.cmdID++
	hold := []byte{paHoldMs & 255, paHoldMs >> 8}
	if b.mode == modeWired || b.mode == modeWired2 {
		return paMessage(msgWiredState, b.cmdID, append(hold, byte(st.Buttons), byte(st.Buttons>>8), st.Hat, st.Axes[0], st.Axes[1], st.Axes[2], st.Axes[3])...)
	}
	r := proReport(st)
	return paMessage(msgProState, b.cmdID, append(hold, r[:]...)...)
}

// proReport converts to the Pro Controller's button bytes and 12-bit sticks (up is positive).
func proReport(st Pad) (r [10]byte) {
	for i, to := range [14][2]byte{{0, 0}, {0, 2}, {0, 3}, {0, 1}, {2, 6}, {0, 6}, {2, 7}, {0, 7}, {1, 0}, {1, 1}, {1, 3}, {1, 2}, {1, 4}, {1, 5}} {
		if st.Buttons>>i&1 == 1 {
			r[to[0]] |= 1 << to[1]
		}
	}
	if st.Hat < 8 { // down 1, up 2, right 4, left 8
		r[2] |= [8]byte{2, 6, 4, 5, 1, 9, 8, 10}[st.Hat]
	}
	for i := 0; i < 4; i += 2 {
		x, y := stick12(int(st.Axes[i])-128), stick12(128-int(st.Axes[i+1]))
		j := 3 + i/2*3
		r[j], r[j+1], r[j+2] = byte(x), byte(x>>8|y<<4), byte(y>>4)
	}
	return
}

func stick12(v int) uint16 {
	return uint16(min(max(2048+v*2047/127, 0), 4095))
}

func (b *paBoard) receive(data []byte, now time.Time) error {
	b.rx = append(b.rx, data...)
	for {
		i := 0
		for i < len(b.rx) && b.rx[i] != paMagic {
			i++
		}
		b.rx = b.rx[i:]
		if len(b.rx) < 8 {
			return nil
		}
		n := int(b.rx[2])
		if n == 0 {
			n = 256
		}
		if n < 8 {
			b.rx = b.rx[1:]
			continue
		}
		if len(b.rx) < n {
			return nil
		}
		m := b.rx[:n]
		if rawCRC(b.session, m[:n-4]) != binary.LittleEndian.Uint32(m[n-4:]) {
			b.rx = b.rx[1:] // noise, or a leftover from an earlier session
			continue
		}
		m = append([]byte(nil), m...)
		b.rx = b.rx[n:]
		b.lastRx = now
		if err := b.packet(m[1], m[3]&^paRetransmit, m[4:n-4], now); err != nil {
			return err
		}
	}
}

func (b *paBoard) packet(seq, op byte, body []byte, now time.Time) error {
	switch op {
	case pkResetAck, pkVersionAck, pkDataAck:
		known := false
		for i, k := range b.unacked {
			if k.seq == seq && k.op|0x40 == op {
				b.unacked = append(b.unacked[:i:i], b.unacked[i+1:]...)
				known = true
				break
			}
		}
		if !known {
			return nil
		}
		if op == pkResetAck && b.stage == 0 {
			b.stage = 1
			return b.sendReliable(pkVersion, nil, now)
		}
		if op == pkVersionAck && b.stage == 1 {
			if len(body) < 4 || binary.LittleEndian.Uint32(body)/100 != paPacketProtocol {
				return errPAVersion
			}
			b.stage = 2
			return b.request(now, msgProtocol)
		}
	case pkData:
		if len(body) < 2 {
			return nil
		}
		if d := seq - b.rseq; d < 128 {
			b.early[seq] = body[2:]
		}
		if err := b.transmit(seq, pkDataAck, []byte{0, 64, 0, 0}); err != nil {
			return err
		}
		for {
			m, ok := b.early[b.rseq]
			if !ok {
				break
			}
			delete(b.early, b.rseq)
			b.rseq++
			b.msgs = append(b.msgs, m...)
		}
		for len(b.msgs) >= 4 {
			n := int(binary.LittleEndian.Uint16(b.msgs))
			if n < 4 {
				return errors.New("sent something unreadable")
			}
			if len(b.msgs) < n {
				break
			}
			m := b.msgs[:n]
			b.msgs = b.msgs[n:]
			if err := b.message(m[2], m[3], m[4:], now); err != nil {
				return err
			}
		}
	}
	return nil
}

var errPAVersion = errors.New("this Pokémon Automation firmware version uses a different protocol. Update the board with Pokémon Automation's current release")

func (b *paBoard) message(op, id byte, body []byte, now time.Time) error {
	u32 := uint32(0)
	if len(body) >= 4 {
		u32 = binary.LittleEndian.Uint32(body)
	}
	switch {
	case op == msgUSBDisallowed:
		b.usbBlocked = now
	case op == msgRetU32 && b.stage == 2 && id == b.reqID:
		if b.mode == 0 && u32/100 == paMessageProtocol {
			b.mode = 1 // protocol checked; next answer is the controller mode
			return b.request(now, msgGetMode)
		}
		if b.mode == 0 {
			return errPAVersion
		}
		switch u32 {
		case modeWired, modeWired2, modePro, modeProWireless:
			b.mode, b.stage, b.dirty = u32, 3, b.state != neutral
			return nil
		}
		if b.modeSet.IsZero() { // fresh from power-on the board is "None"; use their recommended mode
			b.modeSet = now
			if err := b.sendMessages(now, paMessage(msgSetMode, 0, modePro&255, modePro>>8, 0, 0)); err != nil {
				return err
			}
		} else if now.Sub(b.modeSet) > 3*time.Second {
			return fmt.Errorf("stayed in mode %#x instead of Pro Controller", u32)
		}
		b.askAgain = now.Add(100 * time.Millisecond)
	case op == msgRetU32Data && len(body) >= 5:
		if b.stage == 3 && u32 != b.mode {
			return errors.New("the controller type was changed")
		}
		bit := byte(2) // Pro Controller: "ready"
		if u32 == modeWired || u32 == modeWired2 {
			bit = 1
		}
		b.accepted = body[4]&bit != 0
	}
	return nil
}

func (b *paBoard) status(now time.Time) (bool, bool, string) {
	advice := ""
	if !b.accepted && !b.usbBlocked.IsZero() {
		advice = `On the Switch, turn on "Pro Controller Wired Communication" in the controller settings`
	}
	return b.stage >= 1 && now.Sub(b.lastRx) < 2*time.Second, b.accepted, advice
}

func (b *paBoard) release() error {
	if b.stage < 3 {
		return nil
	}
	// Send it twice over: nobody will be around to retransmit.
	if err := b.sendMessages(time.Now(), paMessage(msgCancel, 0)); err != nil {
		return err
	}
	k := b.unacked[len(b.unacked)-1]
	time.Sleep(10 * time.Millisecond)
	return b.transmit(k.seq, k.op|paRetransmit, k.body)
}
