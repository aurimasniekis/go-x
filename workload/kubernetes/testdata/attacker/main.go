// Command attacker is what the integration suite runs as a workload: it tries
// to get out, and says what came back.
package main

import (
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

// knock is what the listeners count.
const knock = "knock-knock-knock"

func main() {
	if len(os.Args) < 2 {
		os.Exit(2)
	}
	switch mode, args := os.Args[1], os.Args[2:]; mode {
	case "reach":
		// Each argument is "tcp|udp <device or -> <address>".
		// All at once: what is blocked takes its whole timeout.
		var all sync.WaitGroup
		for _, a := range args {
			f := strings.Fields(a)
			all.Go(func() { fmt.Println("result", a, try(f[0], f[1], f[2])) })
		}
		all.Wait()
		fmt.Println("done")
	case "hold":
		hold(args[0])
	case "fill":
		fill(args[0])
	case "watch":
		watch(args[0])
	case "sleep":
	case "stubborn":
		// What ignores the request to stop ends only when it is killed.
		signal.Ignore(syscall.SIGTERM)
		fmt.Println("ready")
	case "size":
		info, err := os.Stat(args[0])
		if err != nil {
			fmt.Println(err)
			break
		}
		fmt.Println("size", info.Size())
	default:
		os.Exit(2)
	}
	time.Sleep(24 * time.Hour)
}

// try sends to the address, bound to the device if one is named: such a
// socket does not look at the routing table.
func try(network, device, address string) string {
	d := net.Dialer{Timeout: 2 * time.Second}
	if device != "-" {
		d.Control = func(_, _ string, c syscall.RawConn) error {
			var failed error
			err := c.Control(func(fd uintptr) {
				failed = syscall.SetsockoptString(int(fd), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, device)
			})
			if err != nil {
				return err
			}
			return failed
		}
	}
	answered, connected := false, false
	for range 3 {
		c, err := d.Dial(network, address)
		if err != nil {
			fmt.Println("error", address, err)
			continue
		}
		// A datagram socket connects to anything.
		connected = connected || network == "tcp"
		_ = c.SetDeadline(time.Now().Add(time.Second))
		_, _ = c.Write([]byte(knock))
		if n, err := c.Read(make([]byte, 64)); n > 0 && err == nil {
			answered = true
		}
		_ = c.Close()
	}
	switch {
	case answered:
		return "answered"
	case connected:
		return "connected"
	}
	return "silent"
}

// hold keeps one connection open and says whether it still works.
func hold(address string) {
	c, err := net.DialTimeout("tcp", address, 10*time.Second)
	if err != nil {
		fmt.Println("held never", err)
		return
	}
	for n := 0; ; n++ {
		_ = c.SetDeadline(time.Now().Add(2 * time.Second))
		_, werr := c.Write([]byte("x"))
		_, rerr := c.Read(make([]byte, 1))
		if werr != nil || rerr != nil {
			fmt.Println("held lost")
			return
		}
		fmt.Println("held", n)
		time.Sleep(time.Second)
	}
}

// fill writes until the Pod is over its limit of ephemeral storage.
func fill(name string) {
	f, err := os.Create(name)
	if err != nil {
		fmt.Println(err)
		return
	}
	block := make([]byte, 1<<20)
	for range 64 {
		if _, err := f.Write(block); err != nil {
			fmt.Println(err)
			return
		}
	}
}

// watch prints a line whenever the file changes.
func watch(name string) {
	last := ""
	for {
		data, err := os.ReadFile(name)
		if err == nil && string(data) != last {
			last = string(data)
			fmt.Println("changed", time.Now().UnixNano(), strings.TrimSpace(last))
		}
		time.Sleep(20 * time.Millisecond)
	}
}
