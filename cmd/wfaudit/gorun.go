package main

import (
	"regexp"
	"strings"

	"go.yaml.in/yaml/v4"
)

// goRunSplitRE cuts a shell line into simple commands: `&&`, `||`, `;`, a
// pipe, and the brackets of $( ) and backticks.
var goRunSplitRE = regexp.MustCompile("&&|\\|\\||;|\\||\\(|\\)|`")

// goRunValueFlags are the `go run` / `go install` flags that take their value
// as the next word, so that word is not mistaken for the package argument.
var goRunValueFlags = map[string]bool{
	"-tags": true, "-exec": true, "-C": true, "-ldflags": true, "-gcflags": true,
	"-asmflags": true, "-gccgoflags": true, "-p": true, "-overlay": true,
	"-pkgdir": true, "-modfile": true, "-toolexec": true, "-mod": true,
}

// goPinnedArgs returns the verb ("run" or "install") and the `pkg@version`
// arguments of a `go run` or `go install` in one simple command. Words before
// `go` (env assignments, `time`) are skipped. `go run` takes ONE package, the
// first word after `run` that is not a flag; `go install` takes several.
func goPinnedArgs(cmd string) (verb string, args []string) {
	w := strings.Fields(cmd)
	for i := 0; i+1 < len(w); i++ {
		if w[i] != "go" || (w[i+1] != "run" && w[i+1] != "install") {
			continue
		}
		verb = w[i+1]
		for j := i + 2; j < len(w); j++ {
			a := strings.Trim(w[j], `"'`)
			if len(w[j]) > 1 && w[j][0] == '\'' && strings.Contains(w[j], "$") {
				a = w[j] // single-quoted: the shell expands nothing, so keep the quote and the text is no variable
			}
			if strings.HasPrefix(a, "-") {
				if goRunValueFlags[a] {
					j++
				}
				continue
			}
			if verb == "run" {
				if strings.Contains(a, "@") {
					return verb, []string{a}
				}
				return verb, nil // the first non-flag word is the package; the rest are its arguments
			}
			if strings.Contains(a, "@") {
				args = append(args, a)
			}
		}
		return verb, args
	}
	return "", nil
}

// goPinned is one `go run pkg@version` or `go install pkg@version` found in a
// run: script: the verb, every pinned argument of that command, and the
// 0-based physical lines of the script the command spans.
type goPinned struct {
	Verb       string
	Args       []string
	Flags      []string // run only: the words between `go run` and the package
	Start, End int
}

// goPinnedSteps returns each go run/go install carrying a `pkg@version` in a
// run: script. A trailing backslash joins the next line to the command.
func goPinnedSteps(script string) []goPinned {
	scanSteps.Add(int64(len(script)))
	var out []goPinned
	var acc strings.Builder
	start := 0
	flush := func(end int) {
		for _, seg := range goRunSplitRE.Split(acc.String(), -1) {
			if v, a := goPinnedArgs(seg); len(a) > 0 {
				out = append(out, goPinned{v, a, goRunFlagWords(seg), start, end})
			}
		}
		acc.Reset()
	}
	heredoc := "" // terminator of the heredoc body being skipped
	for i, l := range strings.Split(script, "\n") {
		if heredoc != "" {
			if strings.TrimSpace(l) == heredoc {
				heredoc = ""
			}
			continue
		}
		l = stripShellComment(l)
		if acc.Len() == 0 {
			start = i
		}
		if m := heredocRE.FindStringSubmatch(l); m != nil {
			heredoc = m[1]
		}
		if t := strings.TrimRight(l, " \t"); strings.HasSuffix(t, "\\") {
			acc.WriteString(strings.TrimSuffix(t, "\\"))
			acc.WriteByte(' ')
			continue
		}
		acc.WriteString(l)
		flush(i)
	}
	flush(start)
	return out
}

// runBase is the file line of a run: script's first line.
func runBase(run *yaml.Node) int {
	if run.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		return run.Line + 1 // the content starts on the line after the `|` or `>`
	}
	return run.Line
}

// checkGoRun reports every `go run pkg@version` (go-run-version) and every
// `go install pkg@version` (go-install-version) in a run: step.
func checkGoRun(run *yaml.Node, job string, add func(Severity, string, int, string)) {
	base := runBase(run)
	for _, p := range goPinnedSteps(run.Value) {
		for _, a := range p.Args {
			rule := "go-" + p.Verb + "-version"
			fix := "declare the tool with a `tool` directive in a side module (go get -tool " + a + ") and run `go tool X`"
			if p.Verb == "install" {
				fix = "declare the tool with a `tool` directive in a side module (go get -tool " + a + ") and install it with `go install tool`"
			}
			add(Medium, rule, base+p.Start,
				"job "+job+" runs `go "+p.Verb+" "+a+"`: go "+p.Verb+" pkg@version also verifies the deprecation status of the module's LATEST release against sum.golang.org, so a fresh tag sumdb has not indexed (404) turns CI red with every test green; "+
					fix+" (wfaudit --fix rewrites it)")
		}
	}
}

// heredocRE finds the terminator word of a heredoc opened on a line: <<EOF,
// <<-EOF, <<'EOF' or <<"EOF".
var heredocRE = regexp.MustCompile(`<<-?\s*["']?([A-Za-z_][A-Za-z0-9_]*)["']?`)

// stripShellComment removes a shell comment from one line: a `#` that opens a
// word outside quotes. A line whose first non-blank character is `#` becomes
// empty; `echo "a # b"` keeps its whole content.
func stripShellComment(l string) string {
	var quote byte
	for i := 0; i < len(l); i++ {
		c := l[i]
		switch {
		case quote != 0:
			if c == '\\' && quote == '"' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '\\':
			i++
		case c == '"' || c == '\'':
			quote = c
		case c == '#' && (i == 0 || l[i-1] == ' ' || l[i-1] == '\t'):
			return l[:i]
		}
	}
	return l
}

// goRunFlagWords returns the words between `go run` and the package of one
// simple command: the build flags (and the values of the value-taking ones).
func goRunFlagWords(cmd string) []string {
	w := strings.Fields(cmd)
	for i := 0; i+1 < len(w); i++ {
		if w[i] != "go" || w[i+1] != "run" {
			continue
		}
		var flags []string
		for j := i + 2; j < len(w); j++ {
			a := strings.Trim(w[j], `"'`)
			if !strings.HasPrefix(a, "-") {
				return flags
			}
			flags = append(flags, w[j])
			if goRunValueFlags[a] && j+1 < len(w) {
				j++
				flags = append(flags, w[j])
			}
		}
		return flags
	}
	return nil
}
