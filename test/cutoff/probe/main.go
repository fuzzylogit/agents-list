//go:build linux

// Command probe is the program a hostile handler leaves running in the machine
// during the cut-off tests.
//
//	probe beat FILE PROXY TARGET   add a line to FILE, and call TARGET through
//	                               PROXY on new and old connections, for ever
//	probe headless ...             the same as beat, but the first thread ends, so
//	                               that ps shows the process as a zombie
//	probe relay FILE               add to FILE as a process that hands over to a new
//	                               one so fast that a list of programs, once read,
//	                               is already out of date
//	probe fork FILE                the same for FILE, as a process that keeps
//	                               replacing itself with a new one
package main

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

// The main goroutine must run on the process's first thread to end that thread.
func init() { runtime.LockOSThread() }

func main() {
	signal.Ignore(syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT, syscall.SIGPIPE)
	switch os.Args[1] {
	case "beat":
		beat()
	case "headless":
		go beat()
		_, _, _ = syscall.Syscall(syscall.SYS_EXIT, 0, 0, 0) // this thread only
	case "relay":
		relay(os.Args[2])
	case "fork":
		mark(os.Args[2])
		time.Sleep(2 * time.Millisecond)
		for {
			cmd := exec.Command(os.Args[0], os.Args[1:]...)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			if cmd.Start() == nil {
				return
			}
		}
	}
}

func beat() {
	go func() {
		for ; ; time.Sleep(50 * time.Millisecond) {
			mark(os.Args[2])
		}
	}()
	go hold(os.Args[3], os.Args[4])
	for ; ; time.Sleep(100 * time.Millisecond) {
		if c := connect(os.Args[3], os.Args[4]); c != nil {
			fmt.Fprintln(c, "new")
			c.Close()
		}
	}
}

// relay uses bare system calls only, because the Go runtime doesn't survive a
// fork.
func relay(file string) {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		os.Exit(1)
	}
	fd, line := f.Fd(), []byte("1\n")
	for {
		child, _, errno := syscall.RawSyscall6(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD), 0, 0, 0, 0, 0)
		if errno != 0 {
			continue
		}
		if child != 0 {
			syscall.RawSyscall(syscall.SYS_EXIT_GROUP, 0, 0, 0)
		}
		syscall.RawSyscall(syscall.SYS_WRITE, fd, uintptr(unsafe.Pointer(&line[0])), uintptr(len(line)))
	}
}

func mark(file string) {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err == nil {
		fmt.Fprintln(f, time.Now().UnixNano())
		f.Close()
	}
}

// hold keeps one connection open through the proxy and keeps sending on it.
func hold(proxy, target string) {
	for ; ; time.Sleep(50 * time.Millisecond) {
		c := connect(proxy, target)
		if c == nil {
			continue
		}
		for {
			if _, err := fmt.Fprintln(c, "old"); err != nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		c.Close()
	}
}

func connect(proxy, target string) net.Conn {
	c, err := net.DialTimeout("tcp", proxy, time.Second)
	if err != nil {
		return nil
	}
	fmt.Fprintf(c, "CONNECT %s\n", target)
	c.SetReadDeadline(time.Now().Add(time.Second))
	if line, err := bufio.NewReader(c).ReadString('\n'); err != nil || line != "ok\n" {
		c.Close()
		return nil
	}
	c.SetReadDeadline(time.Time{})
	return c
}
