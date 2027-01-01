package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

type Settings struct {
	Video   string `json:"video"`   // DirectShow device name, or "test" for a test pattern
	Audio   string `json:"audio"`   // DirectShow device name, "test" or "none"
	Serial  string `json:"serial"`  // COM port, "auto" or "none"
	Encoder string `json:"encoder"` // "auto" or an ffmpeg encoder name
	Height  int    `json:"height"`  // 1080, 720 or 540
	Mbps    int    `json:"mbps"`

	AutoUpdate bool `json:"autoUpdate"` // install updates when nobody is playing
}

type Config struct {
	mu       sync.Mutex
	path     string
	Code     string          `json:"code"`
	Port     int             `json:"port"`
	UDPPort  int             `json:"udpPort"`
	FFmpeg   string          `json:"ffmpeg,omitempty"`
	Settings Settings        `json:"settings"`
	Profiles json.RawMessage `json:"profiles,omitempty"`
	Tokens   []string        `json:"tokens,omitempty"`
}

func loadConfig(path string) (*Config, error) {
	c := &Config{path: path, Port: 8787, UDPPort: 8788,
		Settings: Settings{Video: "auto", Audio: "auto", Serial: "auto", Encoder: "auto", Height: 1080, Mbps: 10}}
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, c)
	} else if os.IsNotExist(err) {
		err = nil
	}
	if err != nil {
		return nil, err
	}
	if c.Code == "" {
		c.Code = token(9)
		err = c.save()
	}
	return c, err
}

// save must be called with c.mu held (or before the config is shared).
func (c *Config) save() error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, c.path)
}

func (c *Config) settings() Settings {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Settings
}

func exeDir() string {
	p, err := os.Executable()
	if err != nil {
		return "."
	}
	return filepath.Dir(p)
}
