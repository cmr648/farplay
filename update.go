package main

// Self-update from this project's GitHub releases. The repository name is baked in by
// the release build, so a copy you build yourself never updates from anywhere.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Set with -ldflags "-X main.version=... -X main.updateRepo=owner/name".
var (
	version    = "0.3.0-dev"
	updateRepo = ""
	updateAPI  = "https://api.github.com"
)

const (
	updateAsset   = "farplay.exe"
	maxUpdateSize = 100 << 20
	envUpdated    = "FARPLAY_UPDATED"
	envUpdateFail = "FARPLAY_UPDATE_FAILED"
)

type release struct {
	version, url, sha256 string
}

type Updater struct {
	mu     sync.Mutex
	latest *release
	status string // progress or the last problem
	busy   bool
	ready  bool // a verified download is waiting and the server should hand over
	stop   func()
}

type updateView struct {
	Enabled   bool   `json:"enabled"`
	Available string `json:"available,omitempty"`
	Status    string `json:"status,omitempty"`
	Busy      bool   `json:"busy"`
}

func (u *Updater) view() updateView {
	u.mu.Lock()
	defer u.mu.Unlock()
	v := updateView{Enabled: updateRepo != "", Status: u.status, Busy: u.busy}
	if u.latest != nil {
		v.Available = u.latest.version
	}
	return v
}

func (u *Updater) say(s string) {
	u.mu.Lock()
	u.status = s
	u.mu.Unlock()
	if s != "" {
		log.Print("Update: ", s)
	}
}

func parseVersion(s string) (v [3]int, ok bool) {
	p := strings.Split(strings.TrimPrefix(s, "v"), ".")
	if len(p) != 3 {
		return v, false
	}
	for i := range p {
		n, err := strconv.Atoi(p[i])
		if err != nil || n < 0 {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

func newer(a, than string) bool {
	x, ok := parseVersion(a)
	y, ok2 := parseVersion(than)
	if !ok || !ok2 {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

func fetch(ctx context.Context, url string, limit int64) ([]byte, error) {
	if !strings.HasPrefix(url, "https://") && !strings.HasPrefix(updateAPI, "http://127.0.0.1") {
		return nil, errors.New("refusing an insecure download")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "farplay/"+version)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, errors.New("can't reach GitHub")
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return nil, fmt.Errorf("GitHub answered %d", r.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = errors.New("the download is too big")
	}
	return b, err
}

func (u *Updater) check() error {
	if updateRepo == "" {
		return errors.New("this copy was built by hand, so it can't update itself")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	b, err := fetch(ctx, updateAPI+"/repos/"+updateRepo+"/releases/latest", 4<<20)
	if err != nil {
		return err
	}
	var r struct {
		Tag    string `json:"tag_name"`
		Assets []struct {
			Name   string `json:"name"`
			URL    string `json:"browser_download_url"`
			Digest string `json:"digest"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	var found *release
	for _, a := range r.Assets {
		if sum, ok := strings.CutPrefix(a.Digest, "sha256:"); ok && a.Name == updateAsset && newer(r.Tag, version) {
			found = &release{strings.TrimPrefix(r.Tag, "v"), a.URL, sum}
		}
	}
	u.mu.Lock()
	u.latest = found
	u.mu.Unlock()
	return nil
}

// download fetches, verifies and test-runs the new version next to the current one.
func (u *Updater) download() error {
	u.mu.Lock()
	r := u.latest
	u.mu.Unlock()
	if r == nil {
		return errors.New("already up to date")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	b, err := fetch(ctx, r.url, maxUpdateSize)
	if err != nil {
		return err
	}
	if sum := sha256.Sum256(b); !strings.EqualFold(hex.EncodeToString(sum[:]), r.sha256) {
		return errors.New("the download was damaged, so nothing was changed")
	}
	next := newPath(exe)
	if err := os.WriteFile(next, b, 0o755); err != nil {
		return fmt.Errorf("can't write next to farplay.exe. Move Farplay to a normal folder: %w", err)
	}
	c, cancel2 := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel2()
	cmd := exec.CommandContext(c, next, "-version")
	tuneProcess(cmd)
	out, err := cmd.Output()
	if got := strings.TrimSpace(string(out)); err != nil || got != r.version {
		os.Remove(next)
		return errors.New("the new version doesn't run on this PC, so nothing was changed")
	}
	return nil
}

// Windows only runs files ending in .exe, and can rename a running one but not delete it.
func newPath(exe string) string { return strings.TrimSuffix(exe, ".exe") + ".new.exe" }
func oldPath(exe string) string { return strings.TrimSuffix(exe, ".exe") + ".old.exe" }

// start runs an update in the background. The caller has checked that nobody is playing.
func (u *Updater) start() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.busy {
		return nil
	}
	if u.latest == nil {
		return errors.New("Farplay is already up to date")
	}
	u.busy, u.status = true, "Downloading "+u.latest.version
	go func() {
		err := u.download()
		if err != nil {
			u.say("Couldn't update: " + err.Error())
			u.mu.Lock()
			u.busy = false
			u.mu.Unlock()
			return
		}
		u.say("Restarting")
		time.Sleep(time.Second) // let screens read the status
		u.mu.Lock()
		u.ready = true
		u.mu.Unlock()
		u.stop()
	}()
	return nil
}

// handOver swaps the files and starts the new version once this one has let go of its
// ports. If the new version doesn't come up, the old one is put back and restarted.
func (u *Updater) handOver(httpPort int) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	u.mu.Lock()
	want := u.latest.version
	u.mu.Unlock()
	os.Remove(oldPath(exe))
	if err := os.Rename(exe, oldPath(exe)); err != nil {
		return relaunch(exe, envUpdateFail+"=Windows wouldn't let Farplay replace itself")
	}
	if err = os.Rename(newPath(exe), exe); err == nil {
		c := successor(exe, envUpdated+"=1")
		if err = c.Start(); err == nil {
			exited := make(chan struct{})
			go func() { c.Wait(); close(exited) }()
			if healthy(httpPort, want, exited) {
				return nil
			}
			c.Process.Kill()
			<-exited
		}
	}
	log.Print("Update: the new version didn't start. Going back to ", version)
	os.Remove(newPath(exe))
	os.Rename(exe, newPath(exe))
	if err := os.Rename(oldPath(exe), exe); err != nil {
		return fmt.Errorf("couldn't restore the previous version; rename %s to farplay.exe: %w", oldPath(exe), err)
	}
	return relaunch(exe, envUpdateFail+"="+want+" didn't start, so Farplay went back to "+version)
}

func successor(exe, env string) *exec.Cmd {
	args := []string{"-no-browser"}
	for _, a := range os.Args[1:] {
		if a != "-no-browser" {
			args = append(args, a)
		}
	}
	c := exec.Command(exe, args...)
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, envUpdated+"=") && !strings.HasPrefix(e, envUpdateFail+"=") {
			c.Env = append(c.Env, e)
		}
	}
	c.Env = append(c.Env, env)
	ownWindow(c)
	return c
}

func relaunch(exe, env string) error { return successor(exe, env).Start() }

func healthy(port int, want string, exited chan struct{}) bool {
	deadline := time.After(20 * time.Second)
	hc := http.Client{Timeout: 2 * time.Second}
	for {
		select {
		case <-exited:
			return false
		case <-deadline:
			return false
		case <-time.After(200 * time.Millisecond):
		}
		r, err := hc.Get(fmt.Sprintf("http://127.0.0.1:%d/api/version", port))
		if err != nil {
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(r.Body, 100))
		r.Body.Close()
		if strings.TrimSpace(string(b)) == want {
			return true
		}
	}
}

// watch looks for updates at startup and every few hours, and tidies up after the last one.
func (u *Updater) watch(auto func() bool) {
	if exe, err := os.Executable(); err == nil {
		go func() {
			time.Sleep(30 * time.Second) // the previous version has exited by now
			os.Remove(oldPath(exe))
			os.Remove(newPath(exe))
		}()
	}
	failed := os.Getenv(envUpdateFail)
	if failed != "" {
		u.say(failed)
	}
	if updateRepo == "" {
		return
	}
	next := time.Now()
	for {
		if !time.Now().Before(next) {
			next = time.Now().Add(6 * time.Hour)
			if err := u.check(); err != nil {
				log.Print("Update check: ", err)
			} else if v := u.view().Available; v != "" {
				log.Printf("Farplay %s is available. Press Update on the setup page or the Thor.", v)
			}
		}
		// Automatic mode gives up after a failure, so a bad release can't cause a restart loop.
		if v := u.view(); failed == "" && v.Available != "" && !v.Busy && v.Status == "" && auto() {
			u.start()
		}
		time.Sleep(5 * time.Second)
	}
}
