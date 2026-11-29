package main

import (
	"path/filepath"
	"regexp"
	"strings"
)

// push is one push found in a Bash line: where it runs, and whether ITS OWN
// simple command carries BUDGETGATE_SKIP=1 (a waiver never reaches another push).
//
// refs are the commits it sends ("HEAD" for a bare push, the source of each
// refspec otherwise; none for a pure deletion). why, when set, says the push
// cannot be located (a variable in a refspec, a pushd): it is NOT JUDGED, never
// judged on the wrong tree.
type push struct {
	dir  string
	skip bool
	refs []string
	why  string
}

var redirect = regexp.MustCompile(`^[0-9]*(>>?|<|&>)`)

// dynamic: the word holds something the shell expands.
func dynamic(s string) bool { return strings.ContainsAny(s, "$`*") }

// pushRefs reads the arguments after `push`: options, the remote, then
// refspecs. It returns the commits to judge, or why they cannot be known.
func pushRefs(args []string) (refs []string, why string) {
	var pos []string
	deleting, tags := false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case redirect.MatchString(a):
			if len(redirect.FindString(a)) == len(a) {
				i++ // `> file`: the next word is the target
			}
		case a == "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		case a == "--all" || a == "--mirror":
			return nil, "`" + a + "` pushes every branch"
		case a == "--tags":
			tags = true
		case a == "--delete" || a == "-d":
			deleting = true
		case a == "-o" || a == "--push-option" || a == "--receive-pack" || a == "--exec" || a == "--repo":
			i++
		case strings.HasPrefix(a, "-"):
		default:
			pos = append(pos, a)
		}
	}
	if deleting {
		return nil, ""
	}
	if len(pos) <= 1 {
		if tags {
			return nil, "`--tags` pushes tags"
		}
		return []string{"HEAD"}, ""
	}
	for _, spec := range pos[1:] {
		if dynamic(spec) {
			return nil, "a variable or a pattern in the refspec `" + spec + "`"
		}
		spec = strings.TrimPrefix(spec, "+")
		if i := strings.Index(spec, ":"); i >= 0 {
			spec = spec[:i]
		}
		if spec != "" { // `:dst` deletes dst: nothing is sent
			refs = append(refs, spec)
		}
	}
	return refs, ""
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
	known := true // false after a pushd, `cd -`, or a cd to a variable
	var walk func(cmd string, inheritSkip bool)
	walk = func(cmd string, inheritSkip bool) {
		// cleared are the simple commands this reader understood. What is left of
		// the line is searched for a push in a shape it does not follow.
		var cleared []string
		add := func(args []string, d string, skip bool) {
			refs, why := pushRefs(args)
			switch {
			case !known:
				why = "the directory is not known after pushd, popd, `cd -` or a variable"
			case dynamic(d):
				why = "the directory holds a variable"
			}
			ps = append(ps, push{dir: d, skip: skip, refs: refs, why: why})
		}
		for _, seg := range splitCommands(cmd) {
			f, skip := stripLead(shellFields(seg), inheritSkip)
			if len(f) == 0 {
				// `env -S 'git push'` strips to nothing and still pushes.
				if !pushish(seg) {
					cleared = append(cleared, seg)
				}
				continue
			}
			switch prog := filepath.Base(f[0]); {
			case prog == "cd":
				switch {
				case len(f) == 1:
				case f[1] == "-" || dynamic(f[1]):
					known = false
				default:
					dir = moveTo(dir, f[1])
				}
				cleared = append(cleared, seg)
			case prog == "pushd" || prog == "popd":
				known = false
				cleared = append(cleared, seg)
			case prog == "gitpush":
				add(f[1:], dir, skip)
				cleared = append(cleared, seg)
			case prog == "git":
				d, sub, rest, alias := gitSub(f[1:], dir)
				switch {
				case alias:
				case sub == "push":
					add(rest, d, skip)
					cleared = append(cleared, seg)
				default:
					cleared = append(cleared, seg)
				}
			case shells[prog] || prog == "eval":
				if arg, ok := shellScript(prog, f[1:]); ok {
					walk(arg, skip)
					cleared = append(cleared, seg)
				}
			}
		}
		rest := cmd
		for _, c := range cleared {
			rest = strings.Replace(rest, c, "", 1)
		}
		if pushish(rest) {
			unsure = append(unsure, strings.TrimSpace(rest))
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

// pushish: what remains of a line, after the commands this reader understood
// are taken out, still says push next to git or a variable: it may push through
// a wrapper or an expansion this reader does not follow (xargs, ssh, env -S,
// a here-string, an alias, $g push).
func pushish(rest string) bool {
	return strings.Contains(rest, "push") && (strings.Contains(rest, "git") || strings.Contains(rest, "$"))
}
