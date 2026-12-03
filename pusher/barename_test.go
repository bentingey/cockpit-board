package main

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// systemCommands are what a fact may call by bare name: shell builtins, and programs in a
// system directory on every machine whose facts use them. Never add one that lives in
// ~/.local/bin: write its absolute path in the fact.
var systemCommands = []string{
	// the shell's own
	"[", "break", "cd", "continue", "echo", "exit", "printf", "read", "set", "true",
	// /usr/bin, /bin and /sbin
	"apt-config", "awk", "cat", "curl", "cut", "date", "df", "find", "findmnt", "flatpak", "git",
	"grep", "head", "hostname", "id", "ip", "journalctl", "launchctl", "ls", "mkdir", "mountpoint", "mv", "nvidia-smi",
	"openssl", "python3", "sed", "sh", "sort", "sqlite3", "ss", "stat", "sudo", "systemctl", "tail",
	"tailscale", "timeout", "tr", "wc",
}

var assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// bareNames lists the words a shell command runs by bare name. It reads only as much shell
// as the host files use: words, quotes, $( ), pipes and lists, redirects and case. Text in
// quotes (a python3 or awk script) is not looked into.
func bareNames(command string) []string {
	type frame struct {
		word            string
		quoted, command bool // in double quotes; the next word names a command
	}
	var (
		names    []string
		stack    []frame
		now      = frame{command: true}
		skip     bool // the next word is a redirect target or timeout's duration
		pattern  bool // in a case pattern, up to its ")"
		caseWord bool // between "case" and its "in"
	)
	end := func() {
		w := now.word
		now.word = ""
		switch {
		case w == "":
		case skip:
			skip = false
		case caseWord:
			if w == "in" {
				caseWord, pattern = false, true
			}
		case w == "esac":
			pattern, now.command = false, false
		case pattern || !now.command:
		case slices.Contains([]string{"if", "then", "else", "elif", "fi", "do", "done", "while", "until", "!", "{", "}"}, w):
		case assignment.MatchString(w):
		case w == "case":
			caseWord = true
		case w == "for":
			now.command = false
		case w == "timeout": // runs the command after its duration
			names, skip = append(names, w), true
		default:
			// A path or a variable (and Q, quoted text) is no bare name.
			if !strings.ContainsAny(w, "/$") && w != "Q" {
				names = append(names, w)
			}
			now.command = false
		}
	}
	// past returns the index of the last byte of the next close at or after i.
	past := func(i int, close string) int {
		if n := strings.Index(command[i:], close); n >= 0 {
			return i + n + len(close) - 1
		}
		return len(command)
	}
	for i := 0; i < len(command); i++ {
		rest := command[i:]
		switch c := command[i]; {
		case c == '\\':
			i++
		case strings.HasPrefix(rest, "$(("):
			i = past(i, "))")
			now.word += "$"
		case strings.HasPrefix(rest, "$("):
			stack = append(stack, now)
			now = frame{command: true}
			i++
		case strings.HasPrefix(rest, "${"):
			i = past(i, "}")
			now.word += "$"
		case now.quoted:
			now.quoted = c != '"'
		case c == '"':
			now.quoted = true
			now.word += "Q"
		case c == '\'':
			i = past(i+1, "'")
			now.word += "Q"
		case c == ' ' || c == '\t':
			end()
		case c == '<' || c == '>':
			if now.word == "1" || now.word == "2" {
				now.word = "" // the 2 of 2>
			}
			end()
			for i+1 < len(command) && (command[i+1] == '>' || command[i+1] == '&') {
				i++
			}
			skip = true
		case c == ')' && pattern:
			end()
			pattern, now.command = false, true
		case c == ')' && len(stack) > 0:
			end()
			now, stack = stack[len(stack)-1], stack[:len(stack)-1]
			now.word += "$"
		case strings.HasPrefix(rest, ";;"):
			end()
			pattern, now.command = true, true
			i++
		case strings.IndexByte(";|&()\n", c) >= 0:
			end()
			now.command = true
		default:
			now.word += string(c)
		}
	}
	end()
	return names
}

func TestBareNames(t *testing.T) {
	got := bareNames(`A=1 timeout 10 mytool status 2>/dev/null | python3 -c 'import os; run(x)'; ` +
		`n="the last $(other-tool fact)'s"; /usr/bin/x "$n" && $COCKPIT_PUSH units; m=$(( $n * 2 )); ` +
		`case "${n%% *}" in a|*b*) self-update >&2 ;; *) exit 1 ;; esac; for u in one two; do usage-report $u; done`)
	want := []string{"timeout", "mytool", "python3", "other-tool", "self-update", "exit", "usage-report"}
	if !slices.Equal(got, want) {
		t.Errorf("bareNames = %q, want %q", got, want)
	}
}

// A fact that calls a ~/.local/bin tool by bare name passes by hand and drops out under the
// service, whose PATH lacks that directory until someone logs in.
func TestFactsCallNoPrivateToolByBareName(t *testing.T) {
	paths, _ := filepath.Glob("hosts/*.yaml")
	for _, p := range paths {
		cfg, err := loadConfig(p)
		if err != nil {
			t.Fatal(err)
		}
		for key, command := range cfg.Facts {
			for _, name := range bareNames(command) {
				// A function the command defines itself is no tool.
				if !slices.Contains(systemCommands, name) && !strings.Contains(command, name+"() {") {
					t.Errorf("%s %s calls %q by bare name: use its absolute path, or list it in systemCommands if every such machine has it in a system directory", p, key, name)
				}
			}
		}
	}
}
