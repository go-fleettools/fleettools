package main

import (
	"os"
	"path/filepath"
	"strings"
)

// The hook denies ONLY WHEN IT IS CERTAIN. Four rounds of review found shell
// shapes a text reader misjudges (a cd in a subshell, a replace loop, a -C in an
// alias...), and every patch opened the next: so the reader is not a shell. It
// understands exactly one shape, and anything else that mentions push is NOT
// JUDGED (a stderr notice, exit 0, an empty stdout).
//
// Certain means: the whole command is ONE simple command, with no shell syntax
// at all; its program is literally git or gitpush (bare, or the ~/.local/bin
// path); its first argument is literally push; there is no -C, --git-dir,
// --work-tree or -c, no GIT_DIR or GIT_WORK_TREE, no env prefix but the waiver;
// and the directory is the cwd of the hook payload.

// push is the one push the hook is certain about.
type push struct {
	dir     string
	skip    string // the reason of a valid BUDGETGATE_SKIP=<reason> prefix ("" none)
	skipBad bool   // a BUDGETGATE_SKIP prefix with no usable reason: it waives nothing
	refs    []string
	why     string // when set, the push is read but its refs cannot be known: NOT JUDGED
	bare    bool   // no refspec: the configuration says what is sent
}

// dynamic: the word holds something the shell expands.
func dynamic(s string) bool { return strings.ContainsAny(s, "$`*?[~") }

// plainLong are the long options whose effect on WHAT is sent the reader knows:
// none changes the set of refs. Everything else is NOT JUDGED.
var plainLong = map[string]bool{
	"--force": true, "--set-upstream": true, "--quiet": true, "--verbose": true,
	"--progress": true, "--force-with-lease": true, "--force-if-includes": true,
	"--atomic": true, "--thin": true, "--porcelain": true,
}

// pushRefs reads the arguments after `push`: options, the remote, then
// refspecs. It returns the commits to judge, or why they cannot be known.
// Duplicates are dropped: a (repo, ref) is judged once per command.
func pushRefs(args []string) (refs []string, why string) {
	refs, why, _ = parsePush(args)
	return refs, why
}

// parsePush is pushRefs that also says when the push names no refspec (bare):
// then git sends what remote.<name>.push or push.default says, not HEAD.
func parsePush(args []string) (refs []string, why string, bare bool) {
	var pos []string
	deleting, tags, noop, localRepo := false, false, false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		case a == "--dry-run" || a == "--help":
			noop = true // sends nothing
		case a == "--all" || a == "--mirror" || a == "--branches":
			return nil, "`" + a + "` pushes every branch", false
		case a == "--tags" || a == "--follow-tags":
			tags = true
		case a == "--delete":
			deleting = true
		case a == "--repo":
			if i+1 < len(args) && (args[i+1] == "." || args[i+1] == "./") {
				localRepo = true // the repository is this one: a local ref moves
			}
			i++
		case a == "-o" || a == "--push-option" || a == "--receive-pack" || a == "--exec":
			i++
		case plainLong[a] || strings.HasPrefix(a, "--force-with-lease=") || strings.HasPrefix(a, "--push-option="):
		case strings.HasPrefix(a, "--"):
			// an option this reader does not know (any --no-* may negate one it
			// does know): what the push does is not certain
			return nil, "the option `" + printable(a) + "` is not one the reader understands", false
		case strings.HasPrefix(a, "-") && len(a) > 1:
			// a bundle of short flags is decoded letter by letter, or not at all
			for _, c := range a[1:] {
				switch c {
				case 'n', 'h':
					noop = true
				case 'd':
					deleting = true
				case 'f', 'u', 'q', 'v':
				default:
					return nil, "the option `" + printable(a) + "` is not one the reader understands", false
				}
			}
		default:
			pos = append(pos, a)
		}
	}
	// git-push(1): --repo is used only when no repository argument is given
	// (verified: `--repo other origin HEAD` pushes to origin), so a positional
	// decides and localRepo holds only without one.
	if deleting || noop || (localRepo && len(pos) == 0) {
		return nil, "", false
	}
	if len(pos) > 0 && (pos[0] == "." || pos[0] == "./") { // a push to this very repository moves a local ref
		return nil, "", false
	}
	if len(pos) > 0 && strings.HasPrefix(pos[0], "..") {
		return nil, "the remote `" + printable(pos[0]) + "` is a path", false
	}
	if tags { // the tags go too, beside whatever else is named, and their commits are not read
		return nil, "`--tags` and `--follow-tags` push tags besides the refspecs", false
	}
	if len(pos) <= 1 {
		return []string{"HEAD"}, "", true
	}
	seen := map[string]bool{}
	for _, spec := range pos[1:] {
		if dynamic(spec) {
			return nil, "a variable or a pattern in the refspec `" + printable(spec) + "`", false
		}
		spec = strings.TrimPrefix(spec, "+")
		if i := strings.Index(spec, ":"); i >= 0 {
			spec = spec[:i]
		}
		if spec != "" && !seen[spec] { // `:dst` deletes dst: nothing is sent
			seen[spec] = true
			refs = append(refs, spec)
		}
	}
	return refs, "", false
}

// pushConfigWhy says why a push with no refspec cannot be read as "HEAD": git
// sends what remote.<name>.push or push.default=matching say. A config that
// cannot be read is the same answer.
func pushConfigWhy(dir string) string {
	if s, err := gitIn(dir, "config", "--get-regexp", `^remote\..*\.push$`); err == nil {
		if strings.TrimSpace(s) != "" {
			return "a remote.<name>.push setting decides what is sent"
		}
	} else if exitCode(err) != 1 { // 1: no such key
		return "the push configuration could not be read: " + err.Error()
	}
	if s, err := gitIn(dir, "config", "--get", "push.default"); err == nil {
		if strings.EqualFold(strings.TrimSpace(s), "matching") {
			return "push.default=matching sends every matching branch"
		}
	} else if exitCode(err) != 1 {
		return "the push configuration could not be read: " + err.Error()
	}
	return ""
}

// quietRedirects are the redirections a push line may carry without being
// anything but a simple command.
var quietRedirects = map[string]bool{"</dev/null": true, ">/dev/null": true, "2>/dev/null": true, "2>&1": true, ">/dev/null 2>&1": true}

// plainWord: no character with a meaning to a shell. `=` is allowed inside a
// word (--force-with-lease=x) and `:` (a refspec); the program word is checked
// apart.
func plainWord(w string) bool {
	return w != "" && !strings.ContainsAny(w, ";&|()`${}\"'\\<>*?[]~!#\n\r\t\v\f")
}

// programs the reader knows: git, gitpush, bare or by the ~/.local/bin path.
func knownProgram(w string) (name string, ok bool) {
	for _, n := range []string{"git", "gitpush"} {
		if w == n || w == "~/.local/bin/"+n {
			return n, true
		}
		if h, err := os.UserHomeDir(); err == nil && h != "" && w == filepath.Join(h, ".local", "bin", n) {
			return n, true
		}
	}
	return "", false
}

// readPush reads a Bash command. certain reports a push this reader is sure of.
// mentions reports a command that is not certain but says push next to git: it
// is NOT JUDGED, and the notice says so.
func readPush(command, cwd string) (p push, certain, mentions bool) {
	mentions = strings.Contains(command, "push") && (strings.Contains(command, "git") || strings.ContainsAny(command, "$\\'\"")) ||
		splicedGit(command)
	words, ok := simpleWords(command)
	if !ok || cwd == "" {
		return p, false, mentions
	}
	for len(words) > 0 && isSkipWord(words[0]) {
		// one bad word voids the waiver, whatever else is said
		if r, ok := skipReason(strings.TrimPrefix(words[0], skipEnv+"=")); ok && !p.skipBad {
			p.skip = r
		} else {
			p.skip, p.skipBad = "", true
		}
		words = words[1:]
	}
	if len(words) < 1 {
		return p, false, mentions
	}
	prog, ok := knownProgram(words[0])
	if !ok {
		return p, false, mentions
	}
	args := words[1:]
	if prog == "git" {
		// the only option tolerated before the subcommand takes no argument and
		// moves nothing; -C, -c, --git-dir, --work-tree and anything else make the
		// directory or the verb something this reader does not follow.
		for len(args) > 0 && (args[0] == "--no-pager" || args[0] == "-P") {
			args = args[1:]
		}
		if len(args) == 0 || args[0] != "push" {
			return p, false, mentions
		}
		args = args[1:]
	}
	p.dir = cwd
	p.refs, p.why, p.bare = parsePush(args)
	return p, true, mentions
}

// simpleWords returns the words of a command that is ONE simple command and
// nothing else, or false. Nothing is unquoted, expanded or interpreted: a word
// with any shell-significant character makes the whole line not simple.
func simpleWords(command string) ([]string, bool) {
	var words []string
	for _, w := range strings.Split(command, " ") {
		if w == "" {
			continue
		}
		words = append(words, w)
	}
	// whitelisted redirections, whole words, at the end only
	for len(words) > 0 && quietRedirects[words[len(words)-1]] {
		words = words[:len(words)-1]
	}
	prog := 0 // the first word that is not a skip word: the program
	for prog < len(words) && isSkipWord(words[prog]) {
		prog++
	}
	for i, w := range words {
		if i < prog {
			if !plainWord(w) { // every leading skip word is checked
				return nil, false
			}
			continue
		}
		if i == prog {
			// the program word is judged whole by knownProgram: git or gitpush,
			// bare or by the ~/.local/bin path, and nothing else
			continue
		}
		if !plainWord(w) {
			return nil, false
		}
	}
	return words, len(words) > 0
}

// gitVerbs are the builtin git subcommands the reader knows are not a push: git
// refuses an alias that shadows a builtin, so any OTHER word in the verb place
// may be an alias for push (alias.p=push) and is NOT JUDGED.
var gitVerbs = map[string]bool{
	"add": true, "am": true, "apply": true, "archive": true, "bisect": true, "blame": true, "branch": true,
	"bundle": true, "cat-file": true, "checkout": true, "cherry-pick": true, "clean": true, "clone": true,
	"commit": true, "commit-tree": true, "config": true, "describe": true, "diff": true, "diff-tree": true,
	"fetch": true, "for-each-ref": true, "format-patch": true, "fsck": true, "gc": true, "grep": true,
	"hash-object": true, "help": true, "init": true, "log": true, "ls-files": true, "ls-remote": true,
	"ls-tree": true, "maintenance": true, "merge": true, "merge-base": true, "mv": true, "notes": true,
	"pull": true, "push": true, "read-tree": true, "rebase": true, "reflog": true, "remote": true,
	"reset": true, "restore": true, "rev-list": true, "rev-parse": true, "revert": true, "rm": true,
	"shortlog": true, "show": true, "show-ref": true, "sparse-checkout": true, "stash": true, "status": true,
	"submodule": true, "switch": true, "symbolic-ref": true, "tag": true, "update-ref": true, "var": true,
	"version": true, "worktree": true, "write-tree": true,
}

var unquote = strings.NewReplacer("'", "", "\"", "", "\\", "")

// splicedGit reports a git or gitpush word that the shell may assemble into
// something else (a quote or a backslash in the program or the verb: g\it,
// p”ush) and a verb git does not know (an alias for push). Only the program and
// the verb are looked at: a quote in a commit message says nothing.
func splicedGit(command string) bool {
	words := strings.Fields(command)
	for i, w := range words {
		w = strings.TrimLeft(w, "(")
		prog, ok := knownProgram(unquote.Replace(w))
		if !ok {
			continue
		}
		if strings.ContainsAny(w, "'\"\\") {
			return true
		}
		if prog != "git" {
			continue
		}
		for j := i + 1; j < len(words); j++ {
			v := words[j]
			switch {
			case v == "-C" || v == "-c" || v == "--git-dir" || v == "--work-tree" || v == "--namespace":
				j++
			case strings.HasPrefix(v, "-"):
			default:
				return strings.ContainsAny(v, "'\"\\") || !gitVerbs[v]
			}
		}
	}
	return false
}
