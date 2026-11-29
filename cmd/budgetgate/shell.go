package main

import (
	"path/filepath"
	"regexp"
	"strings"
)

// push is one push found in a Bash line: where it runs, and whether ITS OWN
// simple command carries BUDGETGATE_SKIP=1 (a waiver never reaches another push).
type push struct {
	dir  string
	skip bool
}

// splitCommands cuts a line into simple commands at the shell's separators
// (; & | newline, parentheses, backticks) outside quotes.
func splitCommands(s string) []string {
	var out []string
	var cur strings.Builder
	quote := rune(0)
	flush := func() {
		if strings.TrimSpace(cur.String()) != "" {
			out = append(out, cur.String())
		}
		cur.Reset()
	}
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case quote != 0:
			cur.WriteRune(r)
			if r == '\\' && quote == '"' && i+1 < len(rs) {
				i++
				cur.WriteRune(rs[i])
			} else if r == quote {
				quote = 0
			}
		case r == '\\' && i+1 < len(rs):
			cur.WriteRune(r)
			i++
			cur.WriteRune(rs[i])
		case r == '"' || r == '\'':
			quote = r
			cur.WriteRune(r)
		case strings.ContainsRune(";&|\n()`", r):
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

// shellFields splits a simple command into words and removes the quotes:
// `"git" 'push'` is git push.
func shellFields(s string) []string {
	var out []string
	var cur strings.Builder
	has := false
	quote := rune(0)
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case quote != 0:
			if r == '\\' && quote == '"' && i+1 < len(rs) {
				i++
				cur.WriteRune(rs[i])
			} else if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\\' && i+1 < len(rs):
			i++
			cur.WriteRune(rs[i])
			has = true
		case r == '"' || r == '\'':
			quote = r
			has = true
		case r == ' ' || r == '\t':
			if has {
				out = append(out, cur.String())
				cur.Reset()
				has = false
			}
		default:
			cur.WriteRune(r)
			has = true
		}
	}
	if has {
		out = append(out, cur.String())
	}
	return out
}

var assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// keywords that precede a command without changing it.
var leadWords = map[string]bool{"then": true, "do": true, "else": true, "elif": true, "if": true, "while": true,
	"until": true, "!": true, "time": true, "command": true, "exec": true, "nohup": true, "builtin": true,
	"{": true, "}": true, "done": true, "fi": true}

// wrappers run the rest of their line as a command; the option set holds the
// options that take an argument.
var wrappers = map[string]map[string]bool{
	"env":  {"-u": true, "-C": true, "-S": true},
	"sudo": {"-u": true, "-g": true, "-h": true, "-p": true, "-C": true, "-D": true, "-R": true, "-T": true, "-U": true},
	"doas": {"-u": true, "-C": true},
}

var shells = map[string]bool{"bash": true, "sh": true, "zsh": true, "dash": true, "ksh": true}

// pushes finds the pushes of a Bash line. It reads text, not a shell: a push it
// recognises is judged, a command that mentions git and push in a shape it does
// not read is returned in unsure (a NOT JUDGED notice), and anything else is a
// command that is not a push.
func pushes(command, cwd string) (ps []push, unsure []string) {
	dir := cwd
	var walk func(cmd string, inheritSkip bool)
	walk = func(cmd string, inheritSkip bool) {
		for _, seg := range splitCommands(cmd) {
			f, skip := stripLead(shellFields(seg), inheritSkip)
			if len(f) == 0 {
				continue
			}
			switch prog := filepath.Base(f[0]); {
			case prog == "cd" && len(f) > 1:
				dir = moveTo(dir, f[1])
			case prog == "gitpush":
				ps = append(ps, push{dir, skip})
			case prog == "git":
				if d, ok := gitPushDir(f[1:], dir); ok {
					ps = append(ps, push{d, skip})
				}
			case shells[prog] || prog == "eval":
				if arg, ok := shellScript(prog, f[1:]); ok {
					walk(arg, skip)
				} else if mentionsPush(f[1:]) {
					unsure = append(unsure, strings.TrimSpace(seg))
				}
			default:
				if mentionsPush(f[1:]) {
					unsure = append(unsure, strings.TrimSpace(seg))
				}
			}
		}
	}
	walk(command, false)
	return ps, unsure
}

// stripLead drops what stands before the command proper: assignments (one of
// them may be the waiver, which is read), keywords (then, do, if...) and
// wrappers (env, sudo) with their options.
func stripLead(f []string, skip bool) ([]string, bool) {
	for len(f) > 0 {
		w := f[0]
		switch {
		case assignment.MatchString(w):
			if w == skipEnv+"=1" {
				skip = true
			}
			f = f[1:]
		case leadWords[w]:
			f = f[1:]
		case wrappers[filepath.Base(w)] != nil:
			takes := wrappers[filepath.Base(w)]
			f = f[1:]
			for len(f) > 0 && strings.HasPrefix(f[0], "-") {
				n := 1
				if takes[f[0]] && len(f) > 1 {
					n = 2
				}
				f = f[n:]
			}
		default:
			return f, skip
		}
	}
	return f, skip
}

// shellScript is the script a shell runs: bash -c 'script', or what eval joins.
func shellScript(prog string, args []string) (string, bool) {
	if prog == "eval" {
		return strings.Join(args, " "), len(args) > 0
	}
	for i, a := range args {
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "c") && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

// mentionsPush: the words hold gitpush, or git and push: a command that may
// push through a wrapper this reader does not know (xargs, timeout, ssh...).
func mentionsPush(words []string) bool {
	git, push := false, false
	for _, w := range words {
		switch filepath.Base(w) {
		case "gitpush":
			return true
		case "git":
			git = true
		case "push":
			push = true
		}
	}
	return git && push
}
