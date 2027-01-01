package main

// Receive-only SCTP endpoint: just enough to accept one pre-negotiated,
// unordered, unreliable WebRTC data channel carrying controller input.

import (
	"crypto/rand"
	"encoding/binary"
	"hash/crc32"
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

type SCTP struct {
	send            func([]byte)
	onData          func([]byte)
	myTag, peerTag  uint32
	cum             uint32
	ahead           map[uint32]bool
	up              bool
	srcPort, dstPrt uint16
}

func newSCTP(send, onData func([]byte)) *SCTP {
	var b [4]byte
	rand.Read(b[:])
	return &SCTP{send: send, onData: onData, myTag: binary.BigEndian.Uint32(b[:]) | 1, ahead: map[uint32]bool{}}
}

func (s *SCTP) reply(chunks ...[]byte) {
	p := make([]byte, 12)
	binary.BigEndian.PutUint16(p, s.dstPrt)
	binary.BigEndian.PutUint16(p[2:], s.srcPort)
	binary.BigEndian.PutUint32(p[4:], s.peerTag)
	for _, c := range chunks {
		p = append(p, c...)
		for len(p)%4 != 0 {
			p = append(p, 0)
		}
	}
	binary.LittleEndian.PutUint32(p[8:], crc32.Checksum(p, castagnoli))
	s.send(p)
}

func chunk(typ byte, body []byte) []byte {
	c := []byte{typ, 0, byte((len(body) + 4) >> 8), byte(len(body) + 4)}
	return append(c, body...)
}

func (s *SCTP) handle(p []byte) {
	if len(p) < 16 {
		return
	}
	want := binary.LittleEndian.Uint32(p[8:])
	c := append([]byte(nil), p...)
	c[8], c[9], c[10], c[11] = 0, 0, 0, 0
	if crc32.Checksum(c, castagnoli) != want {
		return
	}
	s.srcPort, s.dstPrt = binary.BigEndian.Uint16(p), binary.BigEndian.Uint16(p[2:])
	tag := binary.BigEndian.Uint32(p[4:])
	sack := false
	for b := p[12:]; len(b) >= 4; {
		typ, flags, n := b[0], b[1], int(binary.BigEndian.Uint16(b[2:]))
		if n < 4 || n > len(b) {
			break
		}
		v := b[4:n]
		b = b[min(len(b), (n+3)&^3):]
		if typ != 1 && tag != s.myTag {
			return
		}
		switch typ {
		case 1: // INIT
			if len(v) < 16 {
				return
			}
			if !s.up {
				s.peerTag = binary.BigEndian.Uint32(v)
				s.cum = binary.BigEndian.Uint32(v[12:]) - 1
			}
			a := binary.BigEndian.AppendUint32(nil, s.myTag)
			a = binary.BigEndian.AppendUint32(a, 1<<20)
			a = append(a, 0, 16, 0, 16)
			a = binary.BigEndian.AppendUint32(a, s.myTag)
			a = append(a, 0xC0, 0, 0, 4)                                       // forward-TSN supported
			a = append(a, 0, 7, 0, 12, 'f', 'a', 'r', 'p', 'l', 'a', 'y', '1') // state cookie
			s.reply(chunk(2, a))
		case 10: // COOKIE ECHO
			s.up = true
			s.reply(chunk(11, nil))
		case 4: // HEARTBEAT
			s.reply(chunk(5, v))
		case 0: // DATA
			if len(v) < 12 || !s.up {
				continue
			}
			sack = true
			tsn := binary.BigEndian.Uint32(v)
			if int32(tsn-s.cum) <= 0 || s.ahead[tsn] || len(s.ahead) > 4096 {
				continue
			}
			s.ahead[tsn] = true
			s.advance()
			if flags&3 == 3 {
				s.onData(v[12:])
			}
		case 192: // FORWARD TSN
			if len(v) >= 4 {
				if t := binary.BigEndian.Uint32(v); int32(t-s.cum) > 0 {
					s.cum = t
					for k := range s.ahead {
						if int32(k-t) <= 0 {
							delete(s.ahead, k)
						}
					}
					s.advance()
				}
				sack = true
			}
		case 6, 7: // ABORT, SHUTDOWN
			s.up = false
		}
	}
	if sack {
		s.sack()
	}
}

func (s *SCTP) advance() {
	for s.ahead[s.cum+1] {
		delete(s.ahead, s.cum+1)
		s.cum++
	}
}

func (s *SCTP) sack() {
	var gaps []byte
	n := uint16(0)
	left := len(s.ahead)
	for off := uint32(1); left > 0 && off < 4096 && n < 32; off++ {
		if !s.ahead[s.cum+off] {
			continue
		}
		start := off
		for s.ahead[s.cum+off] {
			off++
			left--
		}
		gaps = binary.BigEndian.AppendUint16(gaps, uint16(start))
		gaps = binary.BigEndian.AppendUint16(gaps, uint16(off-1))
		n++
	}
	b := binary.BigEndian.AppendUint32(nil, s.cum)
	b = binary.BigEndian.AppendUint32(b, 1<<20)
	b = binary.BigEndian.AppendUint16(b, n)
	b = append(b, 0, 0)
	s.reply(chunk(3, append(b, gaps...)))
}
