package main

// every: a command's output, read at most once per interval. A push that runs every
// minute, and each `sudo` it runs writes lines to the journal, which buried real sudo use.
//
//	cockpit-push every DURATION COMMAND [ARG...]
//
// Prints the saved output while it is younger than DURATION, else runs the command and
// saves what it prints. A command that fails is not saved, so the next push tries again.

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// sudoMaxAge is how old a reading taken with sudo may be before it is taken again.
const sudoMaxAge = 10 * time.Minute

func every(args []string) error {
	if len(args) < 2 {
		return errors.New("usage: every DURATION COMMAND [ARG...]")
	}
	maxAge, err := time.ParseDuration(args[0])
	if err != nil {
		return err
	}
	name := fmt.Sprintf("every.%.16x", sha256.Sum256([]byte(strings.Join(args[1:], "\x00"))))
	out, err := cached(name, maxAge, func() ([]byte, error) {
		cmd := exec.Command(args[1], args[2:]...)
		cmd.Stderr = os.Stderr
		return cmd.Output()
	})
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(out)
	return err
}

// cached returns what read last returned under name, while that is younger than maxAge,
// else calls it. Callers of one name take turns, so two facts read at the same moment
// share one reading. A failed read is not saved.
func cached(name string, maxAge time.Duration, read func() ([]byte, error)) ([]byte, error) {
	dir, err := stateDir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, name)
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return nil, err
	}
	if fi, err := os.Stat(path); err == nil {
		if age := time.Since(fi.ModTime()); age >= 0 && age < maxAge {
			return os.ReadFile(path)
		}
	}
	out, err := read()
	if err == nil {
		// A reading that can't be saved is still a reading: the next push takes another.
		if werr := writeFile(path, out); werr != nil {
			fmt.Fprintln(os.Stderr, werr)
		}
	}
	return out, err
}
