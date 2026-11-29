package main

import (
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

// goRunSplitRE cuts a shell line into simple commands: `&&`, `||`, `;`, a
// pipe, and the brackets of $( ) and backticks.
var goRunSplitRE = regexp.MustCompile("&&|\\|\\||;|\\||\\(|\\)|`")

// goRunValueFlags are the `go run` flags that take their value as the next
// word, so that word is not mistaken for the package argument.
var goRunValueFlags = map[string]bool{
	"-tags": true, "-exec": true, "-C": true, "-ldflags": true, "-gcflags": true,
	"-asmflags": true, "-gccgoflags": true, "-p": true, "-overlay": true,
	"-pkgdir": true, "-modfile": true, "-toolexec": true, "-mod": true,
}

// goRunVersioned returns the `pkg@version` argument of a `go run` in one
// simple command, or "". Words before `go` (env assignments, `time`) are
// skipped; the package is the first word after `run` that is not a flag.
func goRunVersioned(cmd string) string {
	w := strings.Fields(cmd)
	for i := 0; i+1 < len(w); i++ {
		if w[i] != "go" || w[i+1] != "run" {
			continue
		}
		for j := i + 2; j < len(w); j++ {
			a := strings.Trim(w[j], `"'`)
			if strings.HasPrefix(a, "-") {
				if goRunValueFlags[a] {
					j++
				}
				continue
			}
			if strings.Contains(a, "@") {
				return a
			}
			return "" // the first non-flag word is the package; the rest are its arguments
		}
	}
	return ""
}

// goRunSteps returns, for each `go run pkg@version` in a run: script, the
// argument and its 0-based physical line within the script. A trailing
// backslash joins the next line to the command.
func goRunSteps(script string) (args []string, lines []int) {
	var acc strings.Builder
	start := 0
	flush := func() {
		for _, seg := range goRunSplitRE.Split(acc.String(), -1) {
			if a := goRunVersioned(seg); a != "" {
				args = append(args, a)
				lines = append(lines, start)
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
		flush()
	}
	flush()
	return args, lines
}

// checkGoRun reports every `go run pkg@version` in a run: step.
func checkGoRun(run *yaml.Node, job string, add func(Severity, string, int, string)) {
	args, lines := goRunSteps(run.Value)
	base := run.Line
	if run.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		base++ // the content starts on the line after the `|` or `>`
	}
	for i, a := range args {
		add(Medium, "go-run-version", base+lines[i],
			"job "+job+" runs `go run "+a+"`: go run pkg@version also verifies the deprecation status of the module's LATEST release against sum.golang.org, so a fresh tag sumdb has not indexed (404) turns CI red with every test green; "+
				"declare the tool with a `tool` directive in a side module (go get -tool "+a+") and run `go tool X`")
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
