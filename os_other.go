//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

const nullDevice = "/dev/null"

type fdPort int

func (p fdPort) Write(b []byte) (int, error) { return syscall.Write(int(p), b) }
func (p fdPort) Close() error                { return syscall.Close(int(p)) }
func (p fdPort) Read(b []byte) (int, error) {
	n, err := syscall.Read(int(p), b)
	if err == syscall.EAGAIN {
		return 0, nil
	}
	return max(n, 0), err
}

func openSerial(name string, baud int) (port, error) {
	if out, err := exec.Command("stty", "-F", name, fmt.Sprint(baud), "raw", "-echo").CombinedOutput(); err != nil {
		return nil, fmt.Errorf("%s", out)
	}
	fd, err := syscall.Open(name, syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	return fdPort(fd), nil
}

func listSerial() []string {
	a, _ := filepath.Glob("/dev/ttyUSB*")
	b, _ := filepath.Glob("/dev/ttyACM*")
	return append(a, b...)
}

func tuneProcess(c *exec.Cmd) {}

func openBrowser(url string) { fmt.Fprintln(os.Stderr, "Open", url) }

func ownWindow(c *exec.Cmd) { c.Stdout, c.Stderr = os.Stdout, os.Stderr }

func attachConsole() {}
