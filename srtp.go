package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/binary"
)

// srtpKeys protects one direction of an SRTP/SRTCP session.
type srtpKeys struct {
	gcm               bool
	rtpAEAD, rtcpAEAD cipher.AEAD
	rtpBlk, rtcpBlk   cipher.Block
	rtpAuth, rtcpAuth []byte
	rtpSalt, rtcpSalt []byte
}

func newSRTPKeys(profile uint16, key, salt []byte) *srtpKeys {
	blk, _ := aes.NewCipher(key)
	kdf := func(label byte, n int) []byte {
		iv := make([]byte, 16)
		copy(iv, salt)
		iv[7] ^= label
		out := make([]byte, n)
		cipher.NewCTR(blk, iv).XORKeyStream(out, out)
		return out
	}
	k := &srtpKeys{gcm: profile == 7, rtpSalt: kdf(2, len(salt)), rtcpSalt: kdf(5, len(salt))}
	if k.gcm {
		k.rtpAEAD, k.rtcpAEAD = newGCM(kdf(0, 16)), newGCM(kdf(3, 16))
	} else {
		k.rtpBlk, _ = aes.NewCipher(kdf(0, 16))
		k.rtcpBlk, _ = aes.NewCipher(kdf(3, 16))
		k.rtpAuth, k.rtcpAuth = kdf(1, 20), kdf(4, 20)
	}
	return k
}

func xor(dst, src []byte) {
	for i := range src {
		dst[i] ^= src[i]
	}
}

// protectRTP encrypts pkt (header of hlen bytes + payload) and returns a new slice.
func (k *srtpKeys) protectRTP(pkt []byte, hlen int, roc uint32) []byte {
	out := make([]byte, hlen, len(pkt)+16)
	copy(out, pkt[:hlen])
	if k.gcm {
		iv := make([]byte, 12)
		copy(iv[2:6], pkt[8:12])
		binary.BigEndian.PutUint32(iv[6:], roc)
		copy(iv[10:], pkt[2:4])
		xor(iv, k.rtpSalt)
		return k.rtpAEAD.Seal(out, iv, pkt[hlen:], pkt[:hlen])
	}
	iv := make([]byte, 16)
	copy(iv[4:8], pkt[8:12])
	binary.BigEndian.PutUint32(iv[8:], roc)
	copy(iv[12:14], pkt[2:4])
	xor(iv, k.rtpSalt)
	out = out[:len(pkt)]
	cipher.NewCTR(k.rtpBlk, iv).XORKeyStream(out[hlen:], pkt[hlen:])
	m := hmac.New(sha1.New, k.rtpAuth)
	m.Write(out)
	m.Write(binary.BigEndian.AppendUint32(nil, roc))
	return append(out, m.Sum(nil)[:10]...)
}

func (k *srtpKeys) unprotectRTCP(p []byte) []byte {
	if k.gcm {
		if len(p) < 8+16+4 {
			return nil
		}
		tail := p[len(p)-4:]
		if tail[0]&0x80 == 0 {
			return nil
		}
		iv := make([]byte, 12)
		copy(iv[2:6], p[4:8])
		copy(iv[8:], tail)
		iv[8] &= 0x7f
		xor(iv, k.rtcpSalt)
		aad := append(append(make([]byte, 0, 12), p[:8]...), tail...)
		pt, err := k.rtcpAEAD.Open(append(make([]byte, 0, len(p)), p[:8]...), iv, p[8:len(p)-4], aad)
		if err != nil {
			return nil
		}
		return pt
	}
	if len(p) < 8+4+10 {
		return nil
	}
	body, tag := p[:len(p)-10], p[len(p)-10:]
	m := hmac.New(sha1.New, k.rtcpAuth)
	m.Write(body)
	if !hmac.Equal(m.Sum(nil)[:10], tag) {
		return nil
	}
	idx := binary.BigEndian.Uint32(body[len(body)-4:])
	out := append([]byte(nil), body[:len(body)-4]...)
	if idx&0x80000000 != 0 {
		iv := make([]byte, 16)
		copy(iv[4:8], p[4:8])
		binary.BigEndian.PutUint32(iv[10:], idx&0x7fffffff)
		xor(iv, k.rtcpSalt)
		cipher.NewCTR(k.rtcpBlk, iv).XORKeyStream(out[8:], out[8:])
	}
	return out
}
