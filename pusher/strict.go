package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"
)

// strict runs a fact's program and passes on what it prints when it exits 0. When it
// exits non-zero it prints "exit N" and, as the note, its first line of error output (or of
// output), so a crash or a refused read reads FAULT on the board instead of a stale count
// or 0. A program that isn't installed (it can't start, or exits 126 or 127 printing
// nothing) is off: the fact is left out and reads UNKNOWN, as before it is installed.
func strict(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: strict COMMAND [ARG...]")
	}
	cmd := exec.Command(args[0], args[1:]...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		_, err = os.Stdout.Write(stdout.Bytes())
		return err
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, fs.ErrNotExist), errors.Is(err, fs.ErrPermission):
		return errAbsent
	case !errors.As(err, &ee):
		return err
	}
	code := ee.ExitCode()
	if (code == 126 || code == 127) && strings.TrimSpace(stdout.String()) == "" {
		return errAbsent
	}
	fmt.Println(failedValue(code))
	_, why, _ := firstLines(append(append([]byte("-\n"), stderr.Bytes()...), stdout.Bytes()...))
	if why == "" {
		why = "no output"
	}
	fmt.Println(why)
	return nil
}

// failedValue is what strict pushes for a program that exited non-zero: the cockpit reads
// "exit N" as FAULT (engine.FailedExit). -1 is a program killed by a signal.
func failedValue(code int) string { return fmt.Sprintf("exit %d", code) }
