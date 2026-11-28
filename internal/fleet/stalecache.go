package fleet

// The staleness question costs one REST request. It used to be asked on EVERY
// invocation of every command, and several commands are Claude Code hooks run
// before each Bash call by ~25 sessions: measured 2026-11-28, the shared 5000/h
// budget reached 0 twice in an hour, three requests per Bash call.
//
// Two rules, decided here once so no command has to remember them:
//
//   - a hook invocation never asks (see HookInvocation);
//   - nothing asks more than once per TTL per revision (see cachedCompare).

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-fleettools/fleettools/internal/ghtoken"
)

// CacheTTL is how long an answer (success or failure) is reused.
var CacheTTL = time.Hour

// now and cacheDir are seams for tests.
var (
	now      = time.Now
	cacheDir = func() (string, error) {
		d, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(d, "fleettools", "stalecheck"), nil
	}
	// apiBase is where the compare request goes; a test points it elsewhere.
	apiBase = "https://api.github.com"
	// tokenPath "" means ~/.github-token. GH_TOKEN/GITHUB_TOKEN are never read.
	tokenPath = ""
)

// hookFlags are the flags a Claude Code (or git) hook is registered with. The
// payload then arrives on stdin.
var hookFlags = []string{"hook", "precompact", "pretool", "clock", "agent-hook"}

// HookInvocation reports whether this process was started as a hook: argv names
// a hook flag, OR stdin is a pipe or a regular file -- the way a payload is
// handed over.
//
// Both signals, because each alone fails in a different direction. argv alone
// needs every new hook to be added to hookFlags (a repo test asserts every
// flag registered under cmd/ is covered, so a forgotten one is red). stdin
// alone would miss nothing a hook can do, but cannot be the only signal for
// tests. The cost of a false positive is only a missing staleness note in a
// script that pipes into a fleet tool; the cost of a false negative was an
// empty API budget. Callers use `</dev/null` (a character device, not a
// payload), which stays interactive.
func HookInvocation(args []string, stdin *os.File) bool {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			continue // a bare word "hook" is a value or a subcommand
		}
		a = strings.TrimLeft(a, "-")
		if i := strings.IndexByte(a, '='); i >= 0 {
			a = a[:i]
		}
		for _, h := range hookFlags {
			if a == h {
				return true
			}
		}
	}
	if stdin != nil {
		if st, err := stdin.Stat(); err == nil {
			m := st.Mode()
			if m&os.ModeNamedPipe != 0 || m.IsRegular() {
				return true
			}
		}
	}
	return false
}

// cacheEntry is what is stored per revision.
type cacheEntry struct {
	Checked int64      `json:"checked"` // unix seconds
	Cmp     comparison `json:"cmp"`
	Err     string     `json:"err,omitempty"`
}

func cachePath(ref string) (string, error) {
	d, err := cacheDir()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(Repository + "\x00" + ref))
	return filepath.Join(d, hex.EncodeToString(sum[:16])+".json"), nil
}

// cachedCompare answers from the cache while it is fresh and otherwise asks.
//
// ⛔ A cache that cannot be read, parses badly, or carries a time in the future
// means "ask" -- never "current". A cache that cannot be written costs
// nothing but the next request.
func cachedCompare(ref string, ask func(string) (comparison, error)) (comparison, error) {
	p, perr := cachePath(ref)
	if perr == nil {
		if b, err := os.ReadFile(p); err == nil {
			var e cacheEntry
			if json.Unmarshal(b, &e) == nil && e.Checked > 0 {
				age := now().Sub(time.Unix(e.Checked, 0))
				if age >= 0 && age < CacheTTL {
					if e.Err != "" {
						// ⛔ never silence: a remembered failure says so, with its age
						return comparison{}, fmt.Errorf("%s (last answer %s old)", e.Err, age.Round(time.Second))
					}
					return e.Cmp, nil
				}
			}
		}
	}
	c, err := ask(ref)
	if perr == nil {
		e := cacheEntry{Checked: now().Unix(), Cmp: c}
		if err != nil {
			e.Err = err.Error()
			e.Cmp = comparison{}
		}
		writeCache(p, e)
	}
	return c, err
}

// writeCache stores atomically: a temp file in the same directory, renamed.
func writeCache(p string, e cacheEntry) {
	b, _ := json.Marshal(e) // strings and integers only: it cannot fail
	// a directory that cannot be made makes CreateTemp fail just below
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	f, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return
	}
	_, werr := f.Write(b)
	cerr := f.Close()
	if werr != nil || cerr != nil || os.Rename(f.Name(), p) != nil {
		os.Remove(f.Name())
	}
}

// httpCompare asks GitHub with the token from ~/.github-token, not through gh.
func httpCompare(ref string) (comparison, error) {
	tok, err := ghtoken.Read(tokenPath)
	if err != nil {
		return comparison{}, fmt.Errorf("no usable token: %w", err)
	}
	req, err := http.NewRequest("GET", apiBase+"/repos/"+Repository+"/compare/"+ref+"...HEAD", nil)
	if err != nil {
		return comparison{}, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "fleettools-stalecheck")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return comparison{}, errors.New(firstLine(err.Error()))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return comparison{}, fmt.Errorf("GitHub answered HTTP %d", resp.StatusCode)
	}
	var c comparison
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&c); err != nil {
		return comparison{}, err
	}
	return c, nil
}
