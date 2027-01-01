package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Mode struct {
	W, H  int
	FPS   float64
	Codec string // "-vcodec" value, or "" for raw
	PixF  string
}

type Devices struct {
	Video []string `json:"video"`
	Audio []string `json:"audio"`
}

// Media owns the two ffmpeg processes. They only run while a play screen is connected.
type Media struct {
	cfg *Config
	rtc *RTC
	ff  string

	mu       sync.Mutex
	cancel   context.CancelFunc
	done     chan struct{}
	stopAt   *time.Timer
	status   string
	encoder  string
	mode     string
	warning  string
	frames   atomic.Uint64
	bytesOut atomic.Uint64
	fps      atomic.Int64
	kbps     atomic.Int64
}

func findFFmpeg(custom string) string {
	name := "ffmpeg"
	if runtime.GOOS == "windows" {
		name = "ffmpeg.exe"
	}
	for _, p := range []string{custom, filepath.Join(exeDir(), name)} {
		if p != "" {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	p, _ := exec.LookPath("ffmpeg")
	return p
}

func newMedia(c *Config, r *RTC) *Media {
	m := &Media{cfg: c, rtc: r, ff: findFFmpeg(c.FFmpeg), status: "Idle"}
	go func() {
		var f0, b0 uint64
		for range time.Tick(time.Second) {
			f, b := m.frames.Load(), m.bytesOut.Load()
			m.fps.Store(int64(f - f0))
			m.kbps.Store(int64(b-b0) * 8 / 1000)
			f0, b0 = f, b
		}
	}()
	return m
}

func (m *Media) set(s string) {
	m.mu.Lock()
	changed := m.status != s
	m.status = s
	m.mu.Unlock()
	if changed {
		log.Print("Video: ", s)
	}
}

// want starts capture immediately, or stops it a few seconds after the last player leaves.
func (m *Media) want(on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if on {
		if m.stopAt != nil {
			m.stopAt.Stop()
			m.stopAt = nil
		}
		if m.cancel == nil {
			ctx, cancel := context.WithCancel(context.Background())
			m.cancel, m.done = cancel, make(chan struct{})
			go m.run(ctx, m.done)
		}
	} else if m.cancel != nil && m.stopAt == nil {
		m.stopAt = time.AfterFunc(10*time.Second, m.stop)
	}
}

func (m *Media) stop() {
	m.mu.Lock()
	cancel, done := m.cancel, m.done
	m.cancel, m.stopAt = nil, nil
	m.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
		m.set("Idle")
	}
}

func (m *Media) restart() {
	m.mu.Lock()
	on := m.cancel != nil
	m.mu.Unlock()
	if on {
		m.stop()
		m.want(true)
	}
}

func (m *Media) run(ctx context.Context, done chan struct{}) {
	defer close(done)
	if m.ff == "" {
		m.set("FFmpeg isn't installed on the PC")
		return
	}
	set := m.cfg.settings()
	video, audio, err := m.pickDevices(set)
	if err != nil {
		m.set(err.Error())
		<-ctx.Done()
		return
	}
	m.set("Starting " + video)
	enc := m.pickEncoder(ctx, set.Encoder)
	in, mode := m.videoInput(video)
	m.mu.Lock()
	m.encoder, m.mode = enc, fmt.Sprintf("%dx%d at %.0f fps", mode.W, mode.H, mode.FPS)
	m.warning = ""
	if mode.FPS < 50 {
		m.warning = "This capture card only offers 30 fps, which adds lag. Plug it into a USB 3 port."
	}
	m.mu.Unlock()
	log.Printf("Capturing %s, %s, encoding with %s", video, m.mode, enc)

	var wg sync.WaitGroup
	loop := func(name string, args []string, read func(io.Reader) error) {
		defer wg.Done()
		for ctx.Err() == nil {
			start := time.Now()
			msg := m.pipe(ctx, args, read)
			if ctx.Err() != nil {
				return
			}
			if name == "video" {
				m.set("Capture stopped: " + msg)
			} else {
				log.Printf("Audio stopped: %s", msg)
			}
			if time.Since(start) < 5*time.Second {
				select {
				case <-time.After(2 * time.Second):
				case <-ctx.Done():
				}
			}
		}
	}
	wg.Add(1)
	go loop("video", videoArgs(in, mode, enc, set), func(r io.Reader) error { return m.readFLV(r, mode) })
	if audio != "" {
		wg.Add(1)
		go loop("audio", audioArgs(audio), m.readOgg)
	}
	wg.Wait()
}

func (m *Media) pipe(ctx context.Context, args []string, read func(io.Reader) error) string {
	c := exec.CommandContext(ctx, m.ff, args...)
	tuneProcess(c)
	c.WaitDelay = 2 * time.Second
	var tail tailBuffer
	c.Stderr = &tail
	out, err := c.StdoutPipe()
	if err == nil {
		err = c.Start()
	}
	if err != nil {
		return err.Error()
	}
	rerr := read(bufio.NewReaderSize(out, 1<<18))
	c.Process.Kill()
	c.Wait()
	if s := tail.last(); s != "" {
		return s
	}
	return fmt.Sprint(rerr)
}

type tailBuffer struct {
	mu sync.Mutex
	b  []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > 4096 {
		t.b = append([]byte(nil), t.b[len(t.b)-2048:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) last() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	l := strings.Split(strings.TrimSpace(string(t.b)), "\n")
	return strings.TrimSpace(strings.Join(l[max(0, len(l)-2):], " / "))
}

// ---- devices ----

var reDev = regexp.MustCompile(`"([^"]+)" \((video|audio|none)[^)]*\)`)

func parseDevices(out string) Devices {
	d := Devices{Video: []string{}, Audio: []string{}}
	for _, m := range reDev.FindAllStringSubmatch(out, -1) {
		if m[2] == "audio" {
			d.Audio = append(d.Audio, m[1])
		} else {
			d.Video = append(d.Video, m[1])
		}
	}
	return d
}

func (m *Media) output(args ...string) string {
	if m.ff == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, m.ff, append([]string{"-hide_banner", "-nostdin"}, args...)...)
	tuneProcess(c)
	b, _ := c.CombinedOutput()
	return string(b)
}

func (m *Media) devices() Devices {
	if runtime.GOOS != "windows" {
		return Devices{Video: []string{}, Audio: []string{}}
	}
	return parseDevices(m.output("-list_devices", "true", "-f", "dshow", "-i", "dummy"))
}

// captureLike ranks names used by generic HDMI capture dongles above webcams and microphones.
func captureLike(names []string, words ...string) string {
	for _, w := range words {
		for _, n := range names {
			if strings.Contains(strings.ToLower(n), w) {
				return n
			}
		}
	}
	return ""
}

func (m *Media) pickDevices(s Settings) (video, audio string, err error) {
	video, audio = s.Video, s.Audio
	if video == "test" && audio == "auto" {
		audio = "test"
	}
	if video == "auto" || audio == "auto" {
		d := m.devices()
		if video == "auto" {
			if video = captureLike(d.Video, "capture", "hdmi", "usb video", "usb3", "usb 3", "uhd", "4k", "elgato", "avermedia"); video == "" {
				return "", "", errors.New("No capture card found. Choose it in Setup")
			}
		}
		if audio == "auto" {
			audio = captureLike(d.Audio, "capture", "hdmi", "digital audio interface", "usb3", "usb digital audio", "elgato", "avermedia")
		}
	}
	if audio == "none" {
		audio = ""
	}
	return
}

var reMode = regexp.MustCompile(`(pixel_format|vcodec)=(\S+)\s+min s=\d+x\d+ fps=\S+ max s=(\d+)x(\d+) fps=([\d.]+)`)

func bestMode(out string) (Mode, bool) {
	best, bestScore := Mode{}, -1.0
	for _, x := range reMode.FindAllStringSubmatch(out, -1) {
		md := Mode{}
		md.W, _ = strconv.Atoi(x[3])
		md.H, _ = strconv.Atoi(x[4])
		md.FPS, _ = strconv.ParseFloat(x[5], 64)
		if x[1] == "vcodec" {
			if x[2] != "mjpeg" {
				continue
			}
			md.Codec = x[2]
		} else {
			md.PixF = x[2]
		}
		if md.H > 1080 || md.H < 480 || md.W*9 != md.H*16 || md.FPS > 61 {
			continue
		}
		// 60 fps first (half the capture lag of 30), then resolution, then uncompressed.
		score := float64(md.H) / 10
		if md.FPS > 50 {
			score += 1000
		}
		if md.PixF != "" {
			score++
		}
		if score > bestScore {
			best, bestScore = md, score
		}
	}
	return best, bestScore >= 0
}

func (m *Media) videoInput(dev string) ([]string, Mode) {
	if dev == "test" {
		return []string{"-re", "-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=60"}, Mode{W: 1920, H: 1080, FPS: 60}
	}
	md, ok := bestMode(m.output("-f", "dshow", "-list_options", "true", "-i", "video="+dev))
	a := []string{"-f", "dshow", "-rtbufsize", "64M"}
	if ok {
		a = append(a, "-video_size", fmt.Sprintf("%dx%d", md.W, md.H), "-framerate", strconv.FormatFloat(md.FPS, 'f', -1, 64))
		if md.Codec != "" {
			a = append(a, "-vcodec", md.Codec)
		} else {
			a = append(a, "-pixel_format", md.PixF)
		}
	} else {
		md = Mode{W: 1920, H: 1080, FPS: 60}
	}
	return append(a, "-i", "video="+dev), md
}

// ---- encoders ----

func encoderArgs(enc string) []string {
	switch enc {
	case "h264_nvenc":
		return []string{"-c:v", enc, "-preset", "p1", "-tune", "ull", "-rc", "cbr", "-zerolatency", "1", "-delay", "0", "-bf", "0", "-profile:v", "baseline"}
	case "h264_amf":
		return []string{"-c:v", enc, "-usage", "ultralowlatency", "-quality", "speed", "-rc", "cbr", "-profile:v", "constrained_baseline"}
	case "h264_qsv":
		return []string{"-c:v", enc, "-preset", "veryfast", "-async_depth", "1", "-look_ahead", "0", "-bf", "0", "-profile:v", "baseline"}
	}
	return []string{"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-profile:v", "baseline"}
}

func (m *Media) pickEncoder(ctx context.Context, want string) string {
	if want != "" && want != "auto" {
		return want
	}
	m.mu.Lock()
	cached := m.encoder
	m.mu.Unlock()
	if cached != "" {
		return cached
	}
	for _, e := range []string{"h264_nvenc", "h264_amf", "h264_qsv"} {
		c, cancel := context.WithTimeout(ctx, 6*time.Second)
		a := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=60", "-frames:v", "10", "-pix_fmt", "nv12"}
		cmd := exec.CommandContext(c, m.ff, append(append(a, encoderArgs(e)...), "-f", "null", nullDevice)...)
		tuneProcess(cmd)
		err := cmd.Run()
		cancel()
		if err == nil {
			return e
		}
	}
	return "libx264"
}

func videoArgs(in []string, md Mode, enc string, s Settings) []string {
	a := append([]string{"-hide_banner", "-loglevel", "warning", "-nostdin", "-fflags", "nobuffer", "-flags", "low_delay"}, in...)
	pix := "nv12"
	if enc == "libx264" {
		pix = "yuv420p"
	}
	size := ""
	if s.Height > 0 && s.Height < md.H {
		size = fmt.Sprintf("w=-2:h=%d:flags=fast_bilinear:", s.Height)
	}
	a = append(a, "-an", "-vf", "scale="+size+"out_range=tv:out_color_matrix=bt709,format="+pix, "-fps_mode", "passthrough")
	a = append(a, encoderArgs(enc)...)
	rate, gop := s.Mbps*1000, int(md.FPS+.5)
	return append(a, "-b:v", fmt.Sprintf("%dk", rate), "-maxrate", fmt.Sprintf("%dk", rate),
		"-bufsize", fmt.Sprintf("%dk", rate/15), "-g", strconv.Itoa(gop),
		"-color_range", "tv", "-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709",
		"-f", "flv", "-flvflags", "no_duration_filesize", "-flush_packets", "1", "pipe:1")
}

func audioArgs(dev string) []string {
	a := []string{"-hide_banner", "-loglevel", "warning", "-nostdin", "-fflags", "nobuffer"}
	if dev == "test" {
		a = append(a, "-re", "-f", "lavfi", "-i", "sine=frequency=330:sample_rate=48000")
	} else {
		a = append(a, "-f", "dshow", "-audio_buffer_size", "10", "-i", "audio="+dev)
	}
	return append(a, "-vn", "-ac", "2", "-ar", "48000", "-c:a", "libopus", "-application", "lowdelay", "-frame_duration", "10",
		"-b:a", "128k", "-f", "ogg", "-page_duration", "10000", "-flush_packets", "1", "pipe:1")
}

// ---- stream parsing ----

// readFLV turns ffmpeg's output into frames. FLV is used because every frame carries its
// length, so a frame is sent the moment it is complete instead of when the next one begins.
func (m *Media) readFLV(r io.Reader, md Mode) error {
	h := make([]byte, 13)
	if _, err := io.ReadFull(r, h); err != nil {
		return errors.New("no video arrived")
	}
	var params [][]byte
	first := true
	for {
		if _, err := io.ReadFull(r, h[:11]); err != nil {
			return err
		}
		n := get24(h[1:])
		ts := uint32(get24(h[4:])) | uint32(h[7])<<24
		b := make([]byte, n+4)
		if _, err := io.ReadFull(r, b); err != nil {
			return err
		}
		if b = b[:n]; h[0] != 9 || n < 6 || b[0]&15 != 7 {
			continue
		}
		if b[1] == 0 {
			params = avcParams(b[5:])
			continue
		}
		key := false
		var nals [][]byte
		for p := b[5:]; len(p) > 4; {
			l := int(binary.BigEndian.Uint32(p))
			if l <= 0 || l > len(p)-4 {
				break
			}
			nal := p[4 : 4+l]
			p = p[4+l:]
			switch nal[0] & 31 {
			case 5:
				key = true
				nals = append(nals, nal)
			case 1:
				nals = append(nals, nal)
			case 7, 8:
				if len(params) < 2 {
					params = append(params, nal)
				}
			}
		}
		if len(nals) == 0 {
			continue
		}
		if key {
			nals = append(append([][]byte{}, params...), nals...)
		}
		if first {
			first = false
			m.set("Streaming")
		}
		m.frames.Add(1)
		m.bytesOut.Add(uint64(n))
		for _, s := range m.rtc.sessions() {
			s.sendVideo(nals, key, ts*90)
		}
	}
}

func avcParams(b []byte) (out [][]byte) {
	r := &reader{b: b}
	r.take(5)
	for range r.u8() & 31 {
		out = append(out, bytes.Clone(r.take(r.u16())))
	}
	for range r.u8() {
		out = append(out, bytes.Clone(r.take(r.u16())))
	}
	if r.bad {
		return nil
	}
	return
}

func (m *Media) readOgg(r io.Reader) error {
	h := make([]byte, 27)
	lace := make([]byte, 255)
	var pkt []byte
	ts := uint32(0)
	for {
		if _, err := io.ReadFull(r, h); err != nil {
			return err
		}
		if string(h[:4]) != "OggS" {
			return errors.New("bad audio stream")
		}
		l := lace[:h[26]]
		if _, err := io.ReadFull(r, l); err != nil {
			return err
		}
		for _, n := range l {
			at := len(pkt)
			pkt = append(pkt, make([]byte, n)...)
			if _, err := io.ReadFull(r, pkt[at:]); err != nil {
				return err
			}
			if n == 255 {
				continue
			}
			if !bytes.HasPrefix(pkt, []byte("Opus")) {
				for _, s := range m.rtc.sessions() {
					s.sendAudio(pkt, ts)
				}
				ts += 480
			}
			pkt = pkt[:0]
		}
	}
}
