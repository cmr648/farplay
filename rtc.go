package main

// ICE-lite + DTLS-SRTP + RTP packetisation on a single UDP port.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"log"
	mrand "math/rand/v2"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const rtpPayload = 1100 // stays inside Tailscale's 1280-byte MTU

type RTC struct {
	conn     *net.UDPConn
	id       *Identity
	port     int
	loopback bool
	dropPct  int // test only: simulated outgoing loss

	mu      sync.Mutex
	byUfrag map[string]*Session
	byAddr  map[netip.AddrPort]*Session

	onInput  func(*Session, []byte)
	onChange func()
}

type rtpStream struct {
	ssrc  uint32
	pt    byte
	seq   uint16
	roc   uint32
	cache [1024][]byte
	cseq  [1024]uint32
}

type Session struct {
	rtc        *RTC
	role       string
	ufrag, pwd string
	mu         sync.Mutex
	addr       netip.AddrPort
	dtls       *DTLS
	sctp       *SCTP
	in, out    *srtpKeys
	video      rtpStream
	audio      rtpStream
	delayExt   byte
	gotKey     bool
	lastSeen   time.Time
	created    time.Time
	closed     bool
	up         bool
	sent, nack uint64
}

func newRTC(port int, loopback bool) (*RTC, error) {
	id, err := newIdentity()
	if err != nil {
		return nil, err
	}
	c, err := net.ListenUDP("udp4", &net.UDPAddr{Port: port})
	if err != nil {
		return nil, err
	}
	c.SetReadBuffer(1 << 20)
	c.SetWriteBuffer(4 << 20)
	r := &RTC{conn: c, id: id, port: port, loopback: loopback, byUfrag: map[string]*Session{}, byAddr: map[netip.AddrPort]*Session{}}
	go r.readLoop()
	go r.janitor()
	return r, nil
}

func token(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return strings.NewReplacer("-", "a", "_", "b").Replace(base64.RawURLEncoding.EncodeToString(b))
}

func (r *RTC) readLoop() {
	buf := make([]byte, 2048)
	for {
		n, addr, err := r.conn.ReadFromUDPAddrPort(buf)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil || n < 2 { // Windows reports ICMP errors here; they are harmless
			continue
		}
		p := buf[:n]
		if p[0] < 4 {
			r.stun(p, addr)
			continue
		}
		r.mu.Lock()
		s := r.byAddr[addr]
		r.mu.Unlock()
		if s == nil {
			continue
		}
		s.mu.Lock()
		if !s.closed {
			switch {
			case p[0] >= 20 && p[0] < 64:
				s.lastSeen = time.Now()
				s.dtls.handle(p)
				if s.dtls.failed != nil {
					s.closed = true
				}
			case p[0] >= 128 && p[0] < 192:
				s.rtcp(p)
			}
		}
		s.mu.Unlock()
	}
}

func (r *RTC) janitor() {
	for range time.Tick(100 * time.Millisecond) {
		var gone []*Session
		r.mu.Lock()
		for u, s := range r.byUfrag {
			s.mu.Lock()
			s.dtls.tick()
			if s.closed || time.Since(s.lastSeen) > 8*time.Second {
				s.closed = true
				gone = append(gone, s)
				delete(r.byUfrag, u)
				for a, x := range r.byAddr {
					if x == s {
						delete(r.byAddr, a)
					}
				}
			}
			s.mu.Unlock()
		}
		r.mu.Unlock()
		for _, s := range gone {
			why := "timed out"
			if s.dtls.failed != nil {
				why = s.dtls.failed.Error()
			}
			log.Printf("%s screen disconnected (%s)", s.role, why)
		}
		if len(gone) > 0 {
			r.onChange()
		}
	}
}

func (r *RTC) sessions() []*Session {
	r.mu.Lock()
	defer r.mu.Unlock()
	l := make([]*Session, 0, len(r.byUfrag))
	for _, s := range r.byUfrag {
		l = append(l, s)
	}
	return l
}

func (r *RTC) stun(p []byte, addr netip.AddrPort) {
	if len(p) < 20 || binary.BigEndian.Uint16(p) != 1 || binary.BigEndian.Uint32(p[4:]) != 0x2112A442 {
		return
	}
	var user string
	miAt := -1
	for o := 20; o+4 <= len(p); {
		t, n := binary.BigEndian.Uint16(p[o:]), int(binary.BigEndian.Uint16(p[o+2:]))
		if o+4+n > len(p) {
			return
		}
		switch t {
		case 6:
			user = string(p[o+4 : o+4+n])
		case 8:
			if n == 20 && miAt < 0 {
				miAt = o
			}
		}
		o += 4 + (n+3)&^3
	}
	u, _, _ := strings.Cut(user, ":")
	r.mu.Lock()
	s := r.byUfrag[u]
	r.mu.Unlock()
	if s == nil || miAt < 0 {
		return
	}
	h := append([]byte(nil), p[:miAt]...)
	binary.BigEndian.PutUint16(h[2:], uint16(miAt-20+24))
	m := hmac.New(sha1.New, []byte(s.pwd))
	m.Write(h)
	if !hmac.Equal(m.Sum(nil), p[miAt+4:miAt+24]) {
		return
	}
	r.mu.Lock()
	r.byAddr[addr] = s
	r.mu.Unlock()
	s.mu.Lock()
	nominated := false
	for o := 20; o+4 <= miAt; o += 4 + (int(binary.BigEndian.Uint16(p[o+2:]))+3)&^3 {
		nominated = nominated || binary.BigEndian.Uint16(p[o:]) == 0x25
	}
	if nominated || !s.addr.IsValid() {
		s.addr = addr // also follows the Thor when it hops between Wi-Fi and mobile data
	}
	s.lastSeen = time.Now()
	s.mu.Unlock()

	a := make([]byte, 20, 96)
	binary.BigEndian.PutUint16(a, 0x0101)
	copy(a[4:20], p[4:20])
	ip := addr.Addr().Unmap().As4()
	x := []byte{0, 0x20, 0, 8, 0, 1, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint16(x[6:], addr.Port()^0x2112)
	copy(x[8:], ip[:])
	xor(x[8:], p[4:8])
	a = append(a, x...)
	binary.BigEndian.PutUint16(a[2:], uint16(len(a)-20+24))
	m = hmac.New(sha1.New, []byte(s.pwd))
	m.Write(a)
	a = append(a, 0, 8, 0, 20)
	a = m.Sum(a)
	binary.BigEndian.PutUint16(a[2:], uint16(len(a)-20+8))
	crc := crc32.ChecksumIEEE(a) ^ 0x5354554e
	a = append(a, 0x80, 0x28, 0, 4)
	a = binary.BigEndian.AppendUint32(a, crc)
	r.conn.WriteToUDPAddrPort(a, addr)
}

func (s *Session) write(p []byte) {
	if s.addr.IsValid() {
		s.rtc.conn.WriteToUDPAddrPort(p, s.addr)
	}
}

func (s *Session) writeMedia(p []byte) {
	if s.rtc.dropPct > 0 && mrand.IntN(100) < s.rtc.dropPct {
		return
	}
	s.write(p)
}

func (s *Session) secured(profile uint16, keys []byte) {
	s.up = true
	if profile != 0 {
		n := (len(keys) - 32) / 2
		s.in = newSRTPKeys(profile, keys[:16], keys[32:32+n])
		s.out = newSRTPKeys(profile, keys[16:32], keys[32+n:])
	}
	log.Printf("%s screen connected from %s", s.role, s.addr.Addr())
	go s.rtc.onChange()
}

func (s *Session) rtcp(enc []byte) {
	if s.in == nil {
		return
	}
	p := s.in.unprotectRTCP(enc)
	if p == nil {
		return
	}
	s.lastSeen = time.Now()
	for len(p) >= 8 {
		n := (int(binary.BigEndian.Uint16(p[2:])) + 1) * 4
		if n > len(p) {
			return
		}
		if p[1] == 205 && p[0]&31 == 1 && n >= 16 { // NACK
			st := &s.video
			if binary.BigEndian.Uint32(p[8:]) == s.audio.ssrc {
				st = &s.audio
			}
			for o := 12; o+4 <= n; o += 4 {
				pid, blp := binary.BigEndian.Uint16(p[o:]), binary.BigEndian.Uint16(p[o+2:])
				s.resend(st, pid)
				for i := uint16(0); i < 16; i++ {
					if blp>>i&1 == 1 {
						s.resend(st, pid+i+1)
					}
				}
			}
		}
		p = p[n:]
	}
}

func (s *Session) resend(st *rtpStream, seq uint16) {
	i := seq % 1024
	if st.cache[i] != nil && st.cseq[i] == uint32(seq) {
		s.nack++
		s.writeMedia(st.cache[i])
	}
}

func (s *Session) rtp(st *rtpStream, ts uint32, marker bool, parts ...[]byte) {
	h := make([]byte, 12, 20+rtpPayload+32)
	h[0], h[1] = 0x80, st.pt
	if marker {
		h[1] |= 0x80
	}
	binary.BigEndian.PutUint16(h[2:], st.seq)
	binary.BigEndian.PutUint32(h[4:], ts)
	binary.BigEndian.PutUint32(h[8:], st.ssrc)
	if st == &s.video && s.delayExt != 0 { // playout delay 0..0: show frames as soon as they decode
		h[0] |= 0x10
		h = append(h, 0xBE, 0xDE, 0, 1, s.delayExt<<4|2, 0, 0, 0)
	}
	hl := len(h)
	for _, p := range parts {
		h = append(h, p...)
	}
	enc := s.out.protectRTP(h, hl, st.roc)
	st.cache[st.seq%1024], st.cseq[st.seq%1024] = enc, uint32(st.seq)
	s.sent += uint64(len(enc))
	s.writeMedia(enc)
	st.seq++
	if st.seq == 0 {
		st.roc++
	}
}

// sendVideo packetises one access unit (RFC 6184, packetization-mode 1).
func (s *Session) sendVideo(nals [][]byte, key bool, ts uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.out == nil || s.video.pt == 0 || (!s.gotKey && !key) {
		return
	}
	s.gotKey = true
	for i, n := range nals {
		last := i == len(nals)-1
		if len(n) <= rtpPayload {
			s.rtp(&s.video, ts, last, n)
			continue
		}
		ind, typ := n[0]&0x60|28, n[0]&31
		for b, first := n[1:], true; len(b) > 0; first = false {
			c := min(len(b), rtpPayload-2)
			fu := typ
			if first {
				fu |= 0x80
			}
			if c == len(b) {
				fu |= 0x40
			}
			s.rtp(&s.video, ts, last && c == len(b), []byte{ind, fu}, b[:c])
			b = b[c:]
		}
	}
}

func (s *Session) sendAudio(pkt []byte, ts uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed && s.out != nil && s.audio.pt != 0 {
		s.rtp(&s.audio, ts, false, pkt)
	}
}

func (s *Session) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

var (
	reUfrag = regexp.MustCompile(`(?m)^a=ice-ufrag:(\S+)`)
	reFP    = regexp.MustCompile(`(?mi)^a=fingerprint:sha-256 (\S+)`)
	reMap   = regexp.MustCompile(`(?m)^a=rtpmap:(\d+) (\S+)`)
	reExt   = regexp.MustCompile(`(?m)^a=extmap:(\d+)\S* http://www.webrtc.org/experiments/rtp-hdrext/playout-delay`)
	reMid   = regexp.MustCompile(`(?m)^a=mid:(\S+)`)
)

func sub(re *regexp.Regexp, s string) string {
	if m := re.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return ""
}

// offer creates a session for a browser's SDP offer and returns the SDP answer.
func (r *RTC) offer(sdp, role string) (string, error) {
	sdp = strings.ReplaceAll(sdp, "\r", "")
	fp := sub(reFP, sdp)
	if fp == "" || sub(reUfrag, sdp) == "" {
		return "", errors.New("unusable offer")
	}
	now := time.Now()
	s := &Session{rtc: r, role: role, ufrag: token(6), pwd: token(24), lastSeen: now, created: now}
	s.video.ssrc, s.audio.ssrc = mrand.Uint32()|1, mrand.Uint32()&^1
	s.video.seq, s.audio.seq = uint16(mrand.IntN(30000)), uint16(mrand.IntN(30000))
	s.sctp = newSCTP(func(p []byte) { s.dtls.writeApp(p) }, func(p []byte) { r.onInput(s, p) })
	s.dtls = newDTLS(r.id, fp, s.write, func(p []byte) { s.sctp.handle(p) }, s.secured)

	parts := strings.Split(sdp, "\nm=")
	var mids []string
	var media strings.Builder
	for i, sec := range parts[1:] {
		kind, _, _ := strings.Cut(sec, " ")
		mid := sub(reMid, sec)
		mids = append(mids, mid)
		common := fmt.Sprintf("c=IN IP4 0.0.0.0\r\na=mid:%s\r\na=ice-ufrag:%s\r\na=ice-pwd:%s\r\na=fingerprint:sha-256 %s\r\na=setup:passive\r\n", mid, s.ufrag, s.pwd, r.id.fingerprint)
		if i == 0 {
			for j, ip := range r.addresses() {
				common += fmt.Sprintf("a=candidate:%d 1 udp %d %s %d typ host\r\n", j+1, 2130706431-j*256, ip, r.port)
			}
			common += "a=end-of-candidates\r\n"
		}
		switch kind {
		case "video":
			pt := pickH264(sec)
			if pt == 0 {
				return "", errors.New("this browser can't play H.264 video")
			}
			s.video.pt = byte(pt)
			fmt.Fprintf(&media, "m=video 9 UDP/TLS/RTP/SAVPF %d\r\n%sa=sendonly\r\na=rtcp-mux\r\na=rtpmap:%d H264/90000\r\na=rtcp-fb:%d nack\r\na=rtcp-fb:%d nack pli\r\na=fmtp:%d level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f\r\n", pt, common, pt, pt, pt, pt)
			if e := sub(reExt, sec); e != "" {
				n, _ := strconv.Atoi(e)
				if n > 0 && n < 15 {
					s.delayExt = byte(n)
					fmt.Fprintf(&media, "a=extmap:%d http://www.webrtc.org/experiments/rtp-hdrext/playout-delay\r\n", n)
				}
			}
			fmt.Fprintf(&media, "a=msid:v v0\r\na=ssrc:%d cname:v\r\n", s.video.ssrc)
		case "audio":
			for _, m := range reMap.FindAllStringSubmatch(sec, -1) {
				if strings.HasPrefix(strings.ToLower(m[2]), "opus/48000") {
					n, _ := strconv.Atoi(m[1])
					s.audio.pt = byte(n)
				}
			}
			// A separate stream id (and no sender reports) keeps the browser from delaying video to lip-sync.
			fmt.Fprintf(&media, "m=audio 9 UDP/TLS/RTP/SAVPF %d\r\n%sa=sendonly\r\na=rtcp-mux\r\na=rtpmap:%d opus/48000/2\r\na=fmtp:%d minptime=10;useinbandfec=1;stereo=1\r\na=msid:a a0\r\na=ssrc:%d cname:a\r\n", s.audio.pt, common, s.audio.pt, s.audio.pt, s.audio.ssrc)
		case "application":
			fmt.Fprintf(&media, "m=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\n%sa=sctp-port:5000\r\na=max-message-size:65536\r\n", common)
		default:
			return "", errors.New("unsupported media section")
		}
	}
	old := r.sessions()
	r.mu.Lock()
	r.byUfrag[s.ufrag] = s
	r.mu.Unlock()
	for _, o := range old { // one play screen and one deck at a time; the newest wins
		if o.role == role {
			o.close()
		}
	}
	return fmt.Sprintf("v=0\r\no=- %d 1 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\na=ice-lite\r\na=group:BUNDLE %s\r\na=msid-semantic: WMS\r\n", now.UnixNano(), strings.Join(mids, " ")) + media.String(), nil
}

func pickH264(sec string) int {
	best := 0
	for _, m := range reMap.FindAllStringSubmatch(sec, -1) {
		if m[2] != "H264/90000" {
			continue
		}
		f := regexp.MustCompile(`(?m)^a=fmtp:` + m[1] + ` (.*)$`).FindStringSubmatch(sec)
		if f == nil || !strings.Contains(f[1], "packetization-mode=1") {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		if strings.Contains(strings.ToLower(f[1]), "profile-level-id=42e0") {
			return n
		}
		if best == 0 {
			best = n
		}
	}
	return best
}

func (r *RTC) addresses() []string {
	var out []string
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 {
			continue
		}
		as, _ := i.Addrs()
		for _, a := range as {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() == nil || n.IP.IsLinkLocalUnicast() || (n.IP.IsLoopback() && !r.loopback) {
				continue
			}
			out = append(out, n.IP.String())
		}
	}
	return out
}
