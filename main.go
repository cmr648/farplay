// Farplay: play your own Switch 2 from an AYN Thor.
package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

//go:embed web
var webFS embed.FS

type App struct {
	cfg   *Config
	rtc   *RTC
	media *Media
	link  *Link
	upd   Updater

	mu       sync.Mutex
	failures []time.Time
	stats    json.RawMessage
	statsAt  time.Time
	rev      int // bumps when button profiles change, so the other screen reloads them
}

func main() {
	cfgPath := flag.String("config", filepath.Join(exeDir(), "farplay.json"), "settings file")
	loopback := flag.Bool("loopback", false, "allow playing from this PC's own browser (for testing)")
	drop := flag.Int("test-loss", 0, "simulate this percentage of lost packets")
	quiet := flag.Bool("no-browser", false, "don't open the setup page")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	if os.Getenv(envUpdated)+os.Getenv(envUpdateFail) != "" {
		attachConsole()
	}
	log.SetFlags(log.Ltime)
	if err := run(*cfgPath, *loopback, *drop, *quiet); err != nil {
		log.Print("Farplay can't start: ", err)
		if !*quiet {
			fmt.Print("Press Enter to close.")
			fmt.Scanln()
		}
		os.Exit(1)
	}
}

func run(path string, loopback bool, drop int, quiet bool) error {
	cfg, err := loadConfig(path)
	if err != nil {
		return err
	}
	rtc, err := newRTC(cfg.UDPPort, loopback)
	if err != nil {
		return fmt.Errorf("%w (is Farplay already running?)", err)
	}
	rtc.dropPct = drop
	hub := newPadHub()
	a := &App{cfg: cfg, rtc: rtc, media: newMedia(cfg, rtc), link: newLink(cfg, hub)}
	rtc.onInput = func(s *Session, p []byte) { hub.packet(s, p) }
	rtc.onChange = func() {
		on, pad := false, false
		for _, s := range rtc.sessions() {
			s.mu.Lock()
			on = on || (s.role == "play" && s.up && !s.closed)
			pad = pad || (s.up && !s.closed)
			s.mu.Unlock()
		}
		a.media.want(on)
		a.link.use(pad)
	}
	go a.link.run()

	ln, err := net.Listen("tcp4", fmt.Sprintf(":%d", cfg.Port))
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: a.routes(), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	go func() { <-ctx.Done(); srv.Close() }()
	a.upd.stop = func() { srv.Close() }
	go a.upd.watch(func() bool { return cfg.settings().AutoUpdate && !a.playing() })

	fmt.Printf("\n  Farplay %s is running.\n\n  Login code:  %s\n\n  On the Thor, open one of these:\n", version, cfg.Code)
	for _, ip := range rtc.addresses() {
		note := ""
		if isTailscale(ip) {
			note = "   (Tailscale: works away from home)"
		}
		fmt.Printf("    http://%s:%d%s\n", ip, cfg.Port, note)
	}
	fmt.Print("\n  Keep this window open while you play.\n\n")
	if a.media.ff == "" {
		log.Print("FFmpeg wasn't found. Install it with:  winget install Gyan.FFmpeg   then restart Farplay.")
	}
	if !quiet {
		openBrowser(fmt.Sprintf("http://localhost:%d/setup#code=%s", cfg.Port, url.QueryEscape(cfg.Code)))
	}
	err = srv.Serve(ln)
	a.media.stop()
	a.upd.mu.Lock()
	ready := a.upd.ready
	a.upd.mu.Unlock()
	if ready {
		a.link.letGo()
		rtc.conn.Close()
		return a.upd.handOver(cfg.Port)
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (a *App) playing() bool {
	for _, s := range a.rtc.sessions() {
		s.mu.Lock()
		on := s.role == "play" && s.up && !s.closed
		s.mu.Unlock()
		if on {
			return true
		}
	}
	return false
}

func (a *App) update(*http.Request) (any, error) {
	if a.playing() {
		return nil, errors.New("Someone is playing. Disconnect first, then update.")
	}
	return struct{}{}, a.upd.start()
}

func (a *App) updateCheck(*http.Request) (any, error) {
	if err := a.upd.check(); err != nil {
		return nil, fmt.Errorf("Couldn't check: %w", err)
	}
	return a.upd.view(), nil
}

func isTailscale(ip string) bool {
	_, n, _ := net.ParseCIDR("100.64.0.0/10")
	return n.Contains(net.ParseIP(ip))
}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	web, _ := fs.Sub(webFS, "web")
	files := http.FileServerFS(web)
	page := func(w http.ResponseWriter, r *http.Request) { http.ServeFileFS(w, r, web, "index.html") }
	mux.HandleFunc("GET /{$}", page)
	// The deck installs as its own app, and browsers read the manifest link before scripts run.
	index, _ := fs.ReadFile(web, "index.html")
	deck := bytes.ReplaceAll(index, []byte("/manifest.webmanifest"), []byte("/deck.webmanifest"))
	deck = bytes.ReplaceAll(deck, []byte("<title>Farplay</title>"), []byte("<title>Farplay Deck</title>"))
	mux.HandleFunc("GET /deck", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(deck)
	})
	mux.HandleFunc("GET /setup", page)
	mux.Handle("GET /", files)
	mux.HandleFunc("POST /api/login", a.login)
	mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, version) })
	for pat, h := range map[string]func(*http.Request) (any, error){
		"GET /api/state":     a.state,
		"GET /api/devices":   a.devices,
		"POST /api/settings": a.saveSettings,
		"GET /api/profiles":  a.getProfiles,
		"POST /api/profiles": a.saveProfiles,
		"POST /api/offer":    a.offer,
		"POST /api/stats":    a.saveStats,
		"POST /api/logout":   a.logout,
		"POST /api/update":   a.update,
		"POST /api/check":    a.updateCheck,
	} {
		mux.HandleFunc(pat, func(w http.ResponseWriter, r *http.Request) {
			if !a.authed(r) {
				fail(w, 401, "Log in first")
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
			v, err := h(r)
			if err != nil {
				fail(w, 400, err.Error())
				return
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(v)
		})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; media-src 'self' blob:; frame-ancestors 'none'")
		if o := r.Header.Get("Origin"); r.Method == "POST" && o != "" {
			if u, err := url.Parse(o); err != nil || u.Host != r.Host {
				fail(w, 403, "Wrong site")
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func fail(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func (a *App) login(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.failures = slices.DeleteFunc(a.failures, func(t time.Time) bool { return time.Since(t) > time.Minute })
	locked := len(a.failures) >= 8
	a.mu.Unlock()
	if locked {
		fail(w, 429, "Too many wrong codes. Wait a minute and try again.")
		return
	}
	var in struct{ Code string }
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in)
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(in.Code)), []byte(a.cfg.Code)) != 1 {
		a.mu.Lock()
		a.failures = append(a.failures, time.Now())
		a.mu.Unlock()
		fail(w, 401, "That code doesn't match. It's shown in the Farplay window on your PC.")
		return
	}
	t := token(32)
	a.cfg.mu.Lock()
	a.cfg.Tokens = append(a.cfg.Tokens, t)
	if n := len(a.cfg.Tokens); n > 20 {
		a.cfg.Tokens = a.cfg.Tokens[n-20:]
	}
	a.cfg.save()
	a.cfg.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "farplay", Value: t, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 180 * 86400})
	w.Write([]byte("{}"))
}

func (a *App) authed(r *http.Request) bool {
	c, err := r.Cookie("farplay")
	if err != nil {
		return false
	}
	a.cfg.mu.Lock()
	defer a.cfg.mu.Unlock()
	ok := 0
	for _, t := range a.cfg.Tokens {
		ok |= subtle.ConstantTimeCompare([]byte(t), []byte(c.Value))
	}
	return ok == 1
}

func (a *App) logout(r *http.Request) (any, error) {
	c, _ := r.Cookie("farplay")
	a.cfg.mu.Lock()
	defer a.cfg.mu.Unlock()
	a.cfg.Tokens = slices.DeleteFunc(a.cfg.Tokens, func(t string) bool { return t == c.Value })
	return struct{}{}, a.cfg.save()
}

func (a *App) state(*http.Request) (any, error) {
	ok, usb, pad := a.link.get()
	m := a.media
	m.mu.Lock()
	v := map[string]any{"version": version, "ffmpeg": m.ff != "", "video": m.status, "encoder": m.encoder, "mode": m.mode, "warning": m.warning}
	m.mu.Unlock()
	v["fps"], v["kbps"] = m.fps.Load(), m.kbps.Load()
	v["pad"], v["padOk"], v["padUsb"] = pad, ok, usb
	v["settings"], v["update"] = a.cfg.settings(), a.upd.view()
	a.mu.Lock()
	v["rev"] = a.rev
	if time.Since(a.statsAt) < 6*time.Second {
		v["player"] = a.stats
	}
	a.mu.Unlock()
	return v, nil
}

func (a *App) devices(*http.Request) (any, error) {
	a.link.hold(time.Minute) // let the setup page check the ESP32, then free the port again
	return map[string]any{"devices": a.media.devices(), "serial": append([]string{}, listSerial()...)}, nil
}

func (a *App) saveSettings(r *http.Request) (any, error) {
	a.cfg.mu.Lock()
	old := a.cfg.Settings
	s := old
	err := json.NewDecoder(r.Body).Decode(&s)
	switch {
	case err != nil:
	case s.Mbps < 1 || s.Mbps > 50:
		err = errors.New("Bitrate must be 1 to 50 Mbps")
	case s.Height != 1080 && s.Height != 720 && s.Height != 540:
		err = errors.New("Unknown resolution")
	case !slices.Contains([]string{"auto", "h264_nvenc", "h264_amf", "h264_qsv", "libx264"}, s.Encoder):
		err = errors.New("Unknown encoder")
	default:
		a.cfg.Settings = s
		err = a.cfg.save()
	}
	a.cfg.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if s.Serial != old.Serial {
		a.link.hold(time.Minute)
		a.link.restart()
	}
	serialOnly := old
	serialOnly.Serial, serialOnly.AutoUpdate = s.Serial, s.AutoUpdate
	if s != serialOnly {
		if s.Encoder == "auto" && old.Encoder != "auto" {
			a.media.mu.Lock()
			a.media.encoder = ""
			a.media.mu.Unlock()
		}
		go a.media.restart()
	}
	return s, nil
}

func (a *App) getProfiles(*http.Request) (any, error) {
	a.cfg.mu.Lock()
	defer a.cfg.mu.Unlock()
	if a.cfg.Profiles == nil {
		return nil, nil
	}
	return a.cfg.Profiles, nil
}

func (a *App) saveProfiles(r *http.Request) (any, error) {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	if !json.Valid(b) {
		return nil, errors.New("bad profile")
	}
	a.cfg.mu.Lock()
	defer a.cfg.mu.Unlock()
	a.cfg.Profiles = bytes.Clone(b)
	a.mu.Lock()
	a.rev++
	a.mu.Unlock()
	return struct{}{}, a.cfg.save()
}

func (a *App) saveStats(r *http.Request) (any, error) {
	b, err := io.ReadAll(r.Body)
	if err != nil || !json.Valid(b) {
		return nil, errors.New("bad stats")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stats, a.statsAt = b, time.Now()
	return map[string]int{"rev": a.rev}, nil
}

func (a *App) offer(r *http.Request) (any, error) {
	var in struct{ SDP, Role string }
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		return nil, err
	}
	if in.Role != "play" && in.Role != "deck" {
		return nil, errors.New("unknown screen")
	}
	ans, err := a.rtc.offer(in.SDP, in.Role)
	return map[string]string{"sdp": ans}, err
}
