package main

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"

	cli "github.com/go-fleettools/fleettools/internal/hcli"
	"github.com/go-hamadryad/hamadryad/cobra"
)

// sweep judges every turn of the newest `last` transcripts directly under dir
// and prints the counts. It writes nothing. ⛔ A heuristic over prose has its
// false positives counted, not believed: this is the count.
func sweep(cmd *cobra.Command, dir string, last int, show bool, sample int, seed int64) error {
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		return cli.Unanswerable("%v", err)
	}
	type fi struct {
		path string
		mod  int64
	}
	var all []fi
	for _, p := range files {
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			all = append(all, fi{p, st.ModTime().UnixNano()})
		}
	}
	if len(all) == 0 {
		return cli.Unanswerable("no transcript under %s", dir)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].mod > all[j].mod })
	if last > 0 && len(all) > last {
		all = all[:last]
	}
	out := cli.Out(cmd)
	var turns, claims, refused, unread int
	var refusals []string // one rendered entry per refused turn, for --sample
	for _, f := range all {
		fh, err := os.Open(f.path)
		if err != nil {
			unread++
			continue
		}
		judge := func(t turn) {
			turns++
			if len(claimsIn(t.text)) > 0 {
				claims++
			}
			if why := t.judge(); why != "" {
				refused++
				if sample > 0 {
					var b strings.Builder
					kind := "NOREAD"
					if strings.Contains(why, "without naming") {
						kind = "UNNAMED"
					}
					fmt.Fprintf(&b, "%s %s %s\n", clip(filepath.Base(f.path), 8), clip(t.lastUUID, 8), kind)
					for i, c := range claimsIn(t.text) {
						if i == 2 {
							break
						}
						fmt.Fprintf(&b, "  CLAIM %q refs=%v\n", clip(c.sentence, 200), c.refs)
					}
					fmt.Fprintf(&b, "  CALLS %d\n", len(t.calls))
					for _, l := range strings.Split(why, "\n") {
						if strings.HasPrefix(l, "- ") {
							fmt.Fprintf(&b, "  UNREAD %s\n", clip(l[2:], 70))
						}
					}
					// Every call whose output speaks of a merge: the evidence a
					// refusal may have missed, for the hand classification.
					for _, c := range t.calls {
						o := strings.ToLower(c.output)
						if strings.Contains(o, "merge") || strings.Contains(o, "fusion") {
							fmt.Fprintf(&b, "  CALL %q -> %q\n", clip(c.command, 90), clip(strings.Join(strings.Fields(c.output), " "), 120))
						}
					}
					refusals = append(refusals, b.String())
				}
				if show {
					fmt.Fprintf(out, "REFUSED %s %s\n  %s\n", filepath.Base(f.path), t.lastUUID, strings.ReplaceAll(strings.SplitN(why, "\n", 2)[0], "\n", " "))
					for _, c := range t.calls {
						fmt.Fprintf(out, "    CALL %q -> %q\n", clip(c.command, 100), clip(strings.Join(strings.Fields(c.output), " "), 60))
					}
					fmt.Fprintln(out)
				}
			}
		}
		t, saw, err := turnsOf(fh, judge)
		fh.Close()
		if err != nil {
			unread++
			continue
		}
		if saw {
			judge(t)
		}
	}
	if sample > 0 {
		// A seeded draw: the same seed over the same transcripts is the same sample.
		rng := rand.New(rand.NewSource(seed))
		rng.Shuffle(len(refusals), func(i, j int) { refusals[i], refusals[j] = refusals[j], refusals[i] })
		if len(refusals) > sample {
			refusals = refusals[:sample]
		}
		for i, r := range refusals {
			fmt.Fprintf(out, "[%d] %s\n", i+1, r)
		}
	}
	fmt.Fprintf(out, "%d transcript(s), %d turn(s), %d with a merge claim, %d refused, %d unread\n", len(all), turns, claims, refused, unread)
	if unread > 0 {
		return cli.Unanswerable("%d transcript(s) could not be read: the counts are a floor", unread)
	}
	return nil
}
