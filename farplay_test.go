package main

import (
	"encoding/binary"
	"testing"
)

const dshowList = `[dshow @ 01] "USB Video" (video)
[dshow @ 01]   Alternative name "@device_pnp_\\?\usb#vid_534d"
[dshow @ 01] "Integrated Webcam" (video)
[dshow @ 01] "Microphone Array (Realtek(R) Audio)" (audio)
[dshow @ 01] "Digital Audio Interface (USB Digital Audio)" (audio)`

func TestDevices(t *testing.T) {
	d := parseDevices(dshowList)
	if len(d.Video) != 2 || len(d.Audio) != 2 || captureLike(d.Video, "capture", "usb video") != "USB Video" ||
		captureLike(d.Audio, "capture", "digital audio interface") != "Digital Audio Interface (USB Digital Audio)" {
		t.Fatalf("%+v", d)
	}
}

func TestBestMode(t *testing.T) {
	usb2 := `[dshow]   pixel_format=yuyv422  min s=1920x1080 fps=5 max s=1920x1080 fps=5
[dshow]   pixel_format=yuyv422  min s=1280x720 fps=5 max s=1280x720 fps=10
[dshow]   vcodec=mjpeg  min s=1920x1080 fps=5 max s=1920x1080 fps=30
[dshow]   vcodec=mjpeg  min s=1280x720 fps=5 max s=1280x720 fps=60.0002`
	if m, ok := bestMode(usb2); !ok || m.H != 720 || m.Codec != "mjpeg" || m.FPS < 60 {
		t.Fatalf("usb2: %+v", m)
	}
	usb3 := usb2 + `
[dshow]   vcodec=mjpeg  min s=1920x1080 fps=5 max s=1920x1080 fps=60.0002
[dshow]   pixel_format=yuyv422  min s=1920x1080 fps=5 max s=1920x1080 fps=60.0002
[dshow]   vcodec=mjpeg  min s=3840x2160 fps=5 max s=3840x2160 fps=30`
	if m, _ := bestMode(usb3); m.H != 1080 || m.PixF != "yuyv422" {
		t.Fatalf("usb3: %+v", m)
	}
}

func TestPadHub(t *testing.T) {
	h := newPadHub()
	pk := func(seq uint32, b uint16, d, lx byte) []byte {
		p := []byte{'I', 0, 0, 0, 0, 0, 0, d, lx, 128, 128, 128, 0}
		binary.LittleEndian.PutUint32(p[1:], seq)
		binary.LittleEndian.PutUint16(p[5:], b)
		return p
	}
	h.packet("play", pk(5, 1, 1|2, 255))
	h.packet("deck", pk(1, 1<<12, 0, 128))
	h.packet("play", pk(4, 0xff, 0, 0)) // late packet must not win
	if s := h.state(); s.Buttons != 1|1<<12 || s.Hat != 1 || s.Axes[0] != 255 {
		t.Fatalf("%+v", s)
	}
}

func FuzzPackets(f *testing.F) {
	f.Add([]byte{22, 254, 253, 0, 0, 0, 0, 0, 0, 0, 0, 0, 12, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	id, _ := newIdentity()
	f.Fuzz(func(t *testing.T, b []byte) {
		newDTLS(id, "", func([]byte) {}, func([]byte) {}, func(uint16, []byte) {}).handle(b)
		newDTLS(id, "", func([]byte) {}, func([]byte) {}, func(uint16, []byte) {}).clientHello(b)
		s := newSCTP(func([]byte) {}, func([]byte) {})
		s.up, s.myTag = true, 0
		s.handle(b)
		avcParams(b)
		k := newSRTPKeys(7, make([]byte, 16), make([]byte, 12))
		k.unprotectRTCP(b)
	})
}

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"v0.3.10", "0.3.9", true}, {"0.3.9", "0.3.10", false}, {"0.3.1", "0.3.1", false}, {"1.0.0", "0.9.9", true}, {"junk", "0.3.1", false}, {"0.3.2", "0.3.0-dev", false}} {
		if newer(c.a, c.b) != c.want {
			t.Errorf("newer(%q, %q)", c.a, c.b)
		}
	}
}
