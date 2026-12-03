package main

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// Listeners for strict mode (-socket), where the cockpit trusts only Caddy. cockpit.socket (systemd)
// holds Caddy's Unix socket, so it stays put while the cockpit restarts and Caddy's bind mount of its
// folder never goes stale. Without systemd (a test, a manual run) the cockpit binds the socket itself.

// systemdListeners returns the sockets systemd passed (LISTEN_PID is this process), else none. The
// variables are dropped so nothing this process starts inherits them.
func systemdListeners() ([]net.Listener, error) {
	pid, _ := strconv.Atoi(os.Getenv("LISTEN_PID"))
	n, _ := strconv.Atoi(os.Getenv("LISTEN_FDS"))
	for _, k := range []string{"LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES"} {
		os.Unsetenv(k)
	}
	if pid != os.Getpid() || n <= 0 {
		return nil, nil
	}
	var out []net.Listener
	for i := 0; i < n; i++ {
		fd := 3 + i
		syscall.CloseOnExec(fd)
		f := os.NewFile(uintptr(fd), "listen-fd")
		l, err := net.FileListener(f)
		f.Close() // FileListener dups it
		if err != nil {
			return nil, fmt.Errorf("systemd socket %d: %w", fd, err)
		}
		out = append(out, l)
	}
	return out, nil
}

// bindSocket makes Caddy's Unix socket at path, mode 0600, in a folder only this user can open.
func bindSocket(path string) (net.Listener, error) {
	dir := filepath.Dir(path)
	st, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != os.Getuid() {
		return nil, fmt.Errorf("%s is not yours", dir)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s must be mode 0700 (it is %o)", dir, st.Mode().Perm())
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		os.Remove(path)
	}
	old := syscall.Umask(0o177)
	defer syscall.Umask(old)
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	return l, os.Chmod(path, 0o600)
}

// strictListeners splits what the cockpit is serving on into Caddy's socket (the one Unix socket,
// at path) and the loopback TCP listeners, and refuses anything else, so a misconfigured unit stops
// the cockpit instead of trusting the wrong thing.
func strictListeners(ls []net.Listener, path string) (caddy net.Listener, loopback []net.Listener, err error) {
	for _, l := range ls {
		switch a := l.Addr().(type) {
		case *net.UnixAddr:
			if caddy != nil {
				return nil, nil, fmt.Errorf("want one Unix socket, got a second at %s", a.Name)
			}
			if a.Name != path {
				return nil, nil, fmt.Errorf("the Unix socket is %s, want %s", a.Name, path)
			}
			caddy = l
		case *net.TCPAddr:
			ip, _ := netip.AddrFromSlice(a.IP)
			if !ip.Unmap().IsLoopback() {
				return nil, nil, fmt.Errorf("%s is not a loopback address", a)
			}
			loopback = append(loopback, l)
		default:
			return nil, nil, fmt.Errorf("unexpected listener %s", l.Addr())
		}
	}
	if caddy == nil {
		return nil, nil, fmt.Errorf("no Unix socket at %s", path)
	}
	return caddy, loopback, nil
}
