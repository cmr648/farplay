package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"syscall"
	"unsafe"
)

var (
	k32             = syscall.NewLazyDLL("kernel32.dll")
	setCommState    = k32.NewProc("SetCommState")
	setCommTimeouts = k32.NewProc("SetCommTimeouts")
	queryDosDevice  = k32.NewProc("QueryDosDeviceW")
)

const nullDevice = "NUL"

type dcb struct {
	length, baud, flags         uint32
	reserved, xonLim, xoffLim   uint16
	byteSize, parity, stopBits  byte
	xon, xoff, errc, eofc, evtc byte
	reserved1                   uint16
}

type winPort struct{ h syscall.Handle }

func (p winPort) Write(b []byte) (int, error) {
	var n uint32
	err := syscall.WriteFile(p.h, b, &n, nil)
	if err == nil && int(n) != len(b) {
		err = errors.New("write timed out")
	}
	return int(n), err
}

func (p winPort) Read(b []byte) (int, error) {
	var n uint32
	err := syscall.ReadFile(p.h, b, &n, nil)
	return int(n), err
}

func (p winPort) Close() error { return syscall.CloseHandle(p.h) }

func openSerial(name string, baud int) (port, error) {
	u, err := syscall.UTF16PtrFromString(`\\.\` + name)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(u, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		if errors.Is(err, syscall.ERROR_ACCESS_DENIED) {
			err = errPortBusy
		}
		return nil, err
	}
	// Binary mode, DTR on and RTS off: the steady state that never resets an ESP32.
	d := dcb{baud: uint32(baud), flags: 1 | 1<<4, byteSize: 8}
	d.length = uint32(unsafe.Sizeof(d))
	if r, _, e := setCommState.Call(uintptr(h), uintptr(unsafe.Pointer(&d))); r == 0 {
		syscall.CloseHandle(h)
		return nil, e
	}
	t := [5]uint32{0xffffffff, 0, 0, 0, 100}
	if r, _, e := setCommTimeouts.Call(uintptr(h), uintptr(unsafe.Pointer(&t))); r == 0 {
		syscall.CloseHandle(h)
		return nil, e
	}
	return winPort{h}, nil
}

func listSerial() []string {
	var out []string
	var buf [512]uint16
	for i := 1; i <= 64; i++ {
		n := fmt.Sprintf("COM%d", i)
		u, _ := syscall.UTF16PtrFromString(n)
		if r, _, _ := queryDosDevice.Call(uintptr(unsafe.Pointer(u)), uintptr(unsafe.Pointer(&buf)), uintptr(len(buf))); r != 0 {
			out = append(out, n)
		}
	}
	return out
}

func tuneProcess(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x80} // high priority
}

// ownWindow gives an updated copy its own window, because this one closes when we exit.
func ownWindow(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x10} }

// attachConsole points output at that window (Go passes NUL handles to child processes).
func attachConsole() {
	if f, err := os.OpenFile("CONOUT$", os.O_RDWR, 0); err == nil {
		os.Stdout, os.Stderr = f, f
		log.SetOutput(f)
	}
	if f, err := os.OpenFile("CONIN$", os.O_RDWR, 0); err == nil {
		os.Stdin = f
	}
}

func openBrowser(url string) { exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start() }
