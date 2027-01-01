package main

// Minimal DTLS 1.2 server for WebRTC: ECDHE-ECDSA-AES128-GCM-SHA256 only,
// mutual authentication by certificate fingerprint, DTLS-SRTP key export.

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"math/big"
	"strings"
	"time"
)

type Identity struct {
	key         *ecdsa.PrivateKey
	der         []byte
	fingerprint string
}

func fingerprintOf(der []byte) string {
	sum := sha256.Sum256(der)
	const hx = "0123456789ABCDEF"
	var b strings.Builder
	for i, c := range sum {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteByte(hx[c>>4])
		b.WriteByte(hx[c&15])
	}
	return b.String()
}

func newIdentity() (*Identity, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	t := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "farplay"},
		NotBefore: time.Now().Add(-24 * time.Hour), NotAfter: time.Now().AddDate(1, 0, 0)}
	der, err := x509.CreateCertificate(rand.Reader, t, t, &k.PublicKey, k)
	if err != nil {
		return nil, err
	}
	return &Identity{k, der, fingerprintOf(der)}, nil
}

func prf(secret []byte, label string, seed []byte, n int) []byte {
	ls := append([]byte(label), seed...)
	mac := func(parts ...[]byte) []byte {
		h := hmac.New(sha256.New, secret)
		for _, p := range parts {
			h.Write(p)
		}
		return h.Sum(nil)
	}
	out := make([]byte, 0, n+32)
	a := mac(ls)
	for len(out) < n {
		out = append(out, mac(a, ls)...)
		a = mac(a)
	}
	return out[:n]
}

const (
	recCCS, recAlert, recHandshake, recApp = 20, 21, 22, 23

	hsClientHello, hsServerHello, hsCertificate, hsServerKeyExchange = 1, 2, 11, 12
	hsCertRequest, hsServerHelloDone, hsCertVerify, hsClientKeyEx    = 13, 14, 15, 16
	hsFinished                                                       = 20
)

type partialMsg struct {
	typ   byte
	total int
	buf   []byte
	have  []bool
	got   int
}

type DTLS struct {
	id     *Identity
	peerFP string
	send   func([]byte)
	onApp  func([]byte)
	onUp   func(profile uint16, keys []byte)

	transcript        []byte
	nextRecv, nextSnd uint16
	pending           map[uint16]*partialMsg
	queued            [][]byte // epoch-1 records that arrived before the keys

	clientRandom, serverRandom []byte
	ems                        bool
	profile                    uint16
	priv                       *ecdh.PrivateKey
	peerCert                   *x509.Certificate
	verified                   bool
	master                     []byte
	rd, wr                     cipher.AEAD
	rdIV, wrIV                 []byte
	seq                        [2]uint64
	replayTop, replayMask      uint64

	flight     []flightItem
	lastFlight time.Time
	done       bool
	failed     error
}

type flightItem struct {
	typ   byte
	epoch uint16
	data  []byte
}

func newDTLS(id *Identity, peerFP string, send func([]byte), onApp func([]byte), onUp func(uint16, []byte)) *DTLS {
	return &DTLS{id: id, peerFP: strings.ToUpper(peerFP), send: send, onApp: onApp, onUp: onUp, pending: map[uint16]*partialMsg{}}
}

func (d *DTLS) record(typ byte, epoch uint16, payload []byte) []byte {
	s := d.seq[epoch]
	d.seq[epoch]++
	h := make([]byte, 13, 13+len(payload)+24)
	h[0], h[1], h[2] = typ, 0xfe, 0xfd
	binary.BigEndian.PutUint64(h[3:], uint64(epoch)<<48|s)
	if epoch == 0 {
		binary.BigEndian.PutUint16(h[11:], uint16(len(payload)))
		return append(h, payload...)
	}
	binary.BigEndian.PutUint16(h[11:], uint16(8+len(payload)+16))
	nonce := append(append(make([]byte, 0, 12), d.wrIV...), h[3:11]...)
	out := append(h, h[3:11]...)
	return d.wr.Seal(out, nonce, payload, gcmAAD(h, len(payload)))
}

func gcmAAD(h []byte, n int) []byte {
	a := make([]byte, 13)
	copy(a, h[3:11])
	copy(a[8:], h[:3])
	binary.BigEndian.PutUint16(a[11:], uint16(n))
	return a
}

func (d *DTLS) handshakeMsg(typ byte, body []byte) []byte {
	m := make([]byte, 12, 12+len(body))
	m[0] = typ
	put24(m[1:], len(body))
	binary.BigEndian.PutUint16(m[4:], d.nextSnd)
	put24(m[9:], len(body))
	d.nextSnd++
	m = append(m, body...)
	d.transcript = append(d.transcript, m...)
	return m
}

func put24(b []byte, n int) { b[0], b[1], b[2] = byte(n>>16), byte(n>>8), byte(n) }
func get24(b []byte) int    { return int(b[0])<<16 | int(b[1])<<8 | int(b[2]) }

func (d *DTLS) sendFlight() {
	d.lastFlight = time.Now()
	for _, f := range d.flight {
		d.send(d.record(f.typ, f.epoch, f.data))
	}
}

// tick retransmits the server's first flight while the handshake is stuck.
func (d *DTLS) tick() {
	if !d.done && d.failed == nil && len(d.flight) > 0 && time.Since(d.lastFlight) > 250*time.Millisecond {
		d.sendFlight()
	}
}

func (d *DTLS) writeApp(p []byte) {
	if d.done {
		d.send(d.record(recApp, 1, p))
	}
}

func (d *DTLS) handle(pkt []byte) {
	for len(pkt) >= 13 && d.failed == nil {
		n := int(binary.BigEndian.Uint16(pkt[11:]))
		if len(pkt) < 13+n {
			return
		}
		d.handleRecord(pkt[:13+n])
		pkt = pkt[13+n:]
	}
}

func (d *DTLS) handleRecord(r []byte) {
	typ, body := r[0], r[13:]
	epoch := binary.BigEndian.Uint16(r[3:])
	switch epoch {
	case 0:
		if d.done && typ != recHandshake {
			return
		}
	case 1:
		if d.rd == nil {
			if len(d.queued) < 16 {
				d.queued = append(d.queued, bytes.Clone(r))
			}
			return
		}
		if len(body) < 24 {
			return
		}
		seq := binary.BigEndian.Uint64(r[3:]) & (1<<48 - 1)
		if seq+63 < d.replayTop || (seq <= d.replayTop && d.replayMask>>(d.replayTop-seq)&1 == 1) {
			return
		}
		nonce := append(append(make([]byte, 0, 12), d.rdIV...), body[:8]...)
		pt, err := d.rd.Open(nil, nonce, body[8:], gcmAAD(r, len(body)-24))
		if err != nil {
			return
		}
		if seq > d.replayTop {
			d.replayMask = d.replayMask<<(seq-d.replayTop) | 1
			d.replayTop = seq
		} else {
			d.replayMask |= 1 << (d.replayTop - seq)
		}
		body = pt
	default:
		return
	}
	switch typ {
	case recHandshake:
		d.handleFragments(epoch, body)
	case recApp:
		if epoch == 1 && d.done {
			d.onApp(body)
		}
	case recAlert:
		if epoch == 1 && len(body) == 2 && (body[0] == 2 || body[1] == 0) {
			d.failed = errors.New("peer closed the secure channel")
		}
	}
}

func (d *DTLS) handleFragments(epoch uint16, b []byte) {
	for len(b) >= 12 {
		typ, total := b[0], get24(b[1:])
		seq := binary.BigEndian.Uint16(b[4:])
		off, n := get24(b[6:]), get24(b[9:])
		if total > 32768 || off+n > total || len(b) < 12+n {
			return
		}
		frag := b[12 : 12+n]
		b = b[12+n:]
		if seq < d.nextRecv {
			// The peer is repeating itself, so our last flight was probably lost.
			if len(d.flight) > 0 && time.Since(d.lastFlight) > 40*time.Millisecond {
				d.sendFlight()
			}
			continue
		}
		if seq > d.nextRecv+8 || (typ == hsFinished) != (epoch == 1) {
			continue
		}
		p := d.pending[seq]
		if p == nil {
			p = &partialMsg{typ: typ, total: total, buf: make([]byte, total), have: make([]bool, total)}
			d.pending[seq] = p
		}
		if p.total != total || p.typ != typ {
			continue
		}
		for i := range frag {
			if !p.have[off+i] {
				p.have[off+i] = true
				p.got++
			}
		}
		copy(p.buf[off:], frag)
		for {
			q := d.pending[d.nextRecv]
			if q == nil || q.got < q.total {
				break
			}
			delete(d.pending, d.nextRecv)
			m := make([]byte, 12, 12+q.total)
			m[0] = q.typ
			put24(m[1:], q.total)
			binary.BigEndian.PutUint16(m[4:], d.nextRecv)
			put24(m[9:], q.total)
			m = append(m, q.buf...)
			d.nextRecv++
			if err := d.message(q.typ, q.buf, m); err != nil {
				d.failed = err
				return
			}
		}
	}
}

func (d *DTLS) message(typ byte, body, full []byte) error {
	switch typ {
	case hsClientHello:
		if d.nextRecv != 1 {
			return errors.New("unexpected ClientHello")
		}
		d.transcript = append(d.transcript, full...)
		return d.clientHello(body)
	case hsCertificate:
		if d.nextRecv != 2 || len(body) < 6 {
			return errors.New("unexpected certificate")
		}
		n := get24(body[3:])
		if len(body) < 6+n {
			return errors.New("short certificate")
		}
		der := body[6 : 6+n]
		if subtle.ConstantTimeCompare([]byte(fingerprintOf(der)), []byte(d.peerFP)) != 1 {
			return errors.New("certificate does not match the signed-in client")
		}
		c, err := x509.ParseCertificate(der)
		if err != nil {
			return err
		}
		d.peerCert = c
		d.transcript = append(d.transcript, full...)
	case hsClientKeyEx:
		if d.peerCert == nil || d.master != nil || len(body) < 1 || len(body) != 1+int(body[0]) {
			return errors.New("bad key exchange")
		}
		pub, err := d.priv.Curve().NewPublicKey(body[1:])
		if err != nil {
			return err
		}
		pms, err := d.priv.ECDH(pub)
		if err != nil {
			return err
		}
		d.transcript = append(d.transcript, full...)
		if d.ems {
			h := sha256.Sum256(d.transcript)
			d.master = prf(pms, "extended master secret", h[:], 48)
		} else {
			d.master = prf(pms, "master secret", append(bytes.Clone(d.clientRandom), d.serverRandom...), 48)
		}
		kb := prf(d.master, "key expansion", append(bytes.Clone(d.serverRandom), d.clientRandom...), 40)
		d.rd, d.wr = newGCM(kb[:16]), newGCM(kb[16:32])
		d.rdIV, d.wrIV = kb[32:36], kb[36:40]
	case hsCertVerify:
		if d.master == nil || len(body) < 4 {
			return errors.New("unexpected CertificateVerify")
		}
		pub, ok := d.peerCert.PublicKey.(*ecdsa.PublicKey)
		if !ok || binary.BigEndian.Uint16(body) != 0x0403 || len(body) != 4+int(binary.BigEndian.Uint16(body[2:])) {
			return errors.New("unsupported client signature")
		}
		h := sha256.Sum256(d.transcript)
		if !ecdsa.VerifyASN1(pub, h[:], body[4:]) {
			return errors.New("bad client signature")
		}
		d.verified = true
		d.transcript = append(d.transcript, full...)
		q := d.queued
		d.queued = nil
		for _, r := range q {
			d.handleRecord(r)
		}
	case hsFinished:
		if !d.verified {
			return errors.New("client was not verified")
		}
		h := sha256.Sum256(d.transcript)
		if !hmac.Equal(body, prf(d.master, "client finished", h[:], 12)) {
			return errors.New("bad Finished")
		}
		d.transcript = append(d.transcript, full...)
		h = sha256.Sum256(d.transcript)
		fin := d.handshakeMsg(hsFinished, prf(d.master, "server finished", h[:], 12))
		d.flight = []flightItem{{recCCS, 0, []byte{1}}, {recHandshake, 1, fin}}
		d.done = true
		d.sendFlight()
		var keys []byte
		if d.profile != 0 {
			salt := 14
			if d.profile == 7 {
				salt = 12
			}
			keys = prf(d.master, "EXTRACTOR-dtls_srtp", append(bytes.Clone(d.clientRandom), d.serverRandom...), 2*(16+salt))
		}
		d.transcript = nil
		d.onUp(d.profile, keys)
	default:
		return errors.New("unexpected handshake message")
	}
	return nil
}

func newGCM(key []byte) cipher.AEAD {
	b, err := aes.NewCipher(key)
	if err != nil {
		panic(err)
	}
	g, err := cipher.NewGCM(b)
	if err != nil {
		panic(err)
	}
	return g
}

type reader struct {
	b   []byte
	bad bool
}

func (r *reader) take(n int) []byte {
	if r.bad || n > len(r.b) {
		r.bad = true
		return make([]byte, n)
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}
func (r *reader) u8() int  { return int(r.take(1)[0]) }
func (r *reader) u16() int { return int(binary.BigEndian.Uint16(r.take(2))) }

func has16(list []byte, v uint16) bool {
	for i := 0; i+1 < len(list); i += 2 {
		if binary.BigEndian.Uint16(list[i:]) == v {
			return true
		}
	}
	return false
}

func (d *DTLS) clientHello(b []byte) error {
	r := &reader{b: b}
	r.take(2)
	d.clientRandom = bytes.Clone(r.take(32))
	r.take(r.u8())
	r.take(r.u8())
	suites := r.take(r.u16())
	r.take(r.u8())
	ext := &reader{b: r.take(r.u16())}
	if r.bad || !has16(suites, 0xC02B) {
		return errors.New("browser offered no supported cipher")
	}
	curve, group := ecdh.Curve(nil), uint16(0)
	for len(ext.b) > 0 && !ext.bad {
		typ := ext.u16()
		e := &reader{b: ext.take(ext.u16())}
		switch typ {
		case 10:
			g := e.take(e.u16())
			if has16(g, 29) {
				curve, group = ecdh.X25519(), 29
			} else if has16(g, 23) {
				curve, group = ecdh.P256(), 23
			}
		case 14:
			p := e.take(e.u16())
			if has16(p, 7) {
				d.profile = 7
			} else if has16(p, 1) {
				d.profile = 1
			}
		case 23:
			d.ems = true
		}
	}
	if curve == nil {
		return errors.New("browser offered no supported curve")
	}
	var err error
	if d.priv, err = curve.GenerateKey(rand.Reader); err != nil {
		return err
	}
	d.serverRandom = make([]byte, 32)
	rand.Read(d.serverRandom)

	sh := append([]byte{0xfe, 0xfd}, d.serverRandom...)
	sh = append(sh, 0, 0xC0, 0x2B, 0)
	ex := []byte{0xff, 1, 0, 1, 0, 0, 11, 0, 2, 1, 0}
	if d.ems {
		ex = append(ex, 0, 23, 0, 0)
	}
	if d.profile != 0 {
		ex = append(ex, 0, 14, 0, 5, 0, 2, 0, byte(d.profile), 0)
	}
	sh = binary.BigEndian.AppendUint16(sh, uint16(len(ex)))
	sh = append(sh, ex...)

	cert := make([]byte, 6)
	put24(cert, len(d.id.der)+3)
	put24(cert[3:], len(d.id.der))
	cert = append(cert, d.id.der...)

	pub := d.priv.PublicKey().Bytes()
	params := append([]byte{3, byte(group >> 8), byte(group), byte(len(pub))}, pub...)
	h := sha256.New()
	h.Write(d.clientRandom)
	h.Write(d.serverRandom)
	h.Write(params)
	sig, err := ecdsa.SignASN1(rand.Reader, d.id.key, h.Sum(nil))
	if err != nil {
		return err
	}
	ske := append(params, 4, 3, byte(len(sig)>>8), byte(len(sig)))
	ske = append(ske, sig...)

	d.flight = nil
	for _, m := range []struct {
		t byte
		b []byte
	}{{hsServerHello, sh}, {hsCertificate, cert}, {hsServerKeyExchange, ske},
		{hsCertRequest, []byte{1, 64, 0, 2, 4, 3, 0, 0}}, {hsServerHelloDone, nil}} {
		d.flight = append(d.flight, flightItem{recHandshake, 0, d.handshakeMsg(m.t, m.b)})
	}
	d.sendFlight()
	return nil
}
