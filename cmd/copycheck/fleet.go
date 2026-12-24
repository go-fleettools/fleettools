package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/copycheck"
	"github.com/spf13/cobra"
)

const fleetLong = `Compares OUR repositories with each other, in two passes.

  copy        blocks of Go code (identifiers abstracted, so renaming does not
              hide them) and numeric tables present in two repositories.
  functional  packages sharing specification references, object identifiers,
              magic numbers, tables, exported signatures or algorithm names.
              These are CANDIDATES, never verdicts.

Each argument is a directory, or name=directory. vendor/, testdata/, dot
directories and generated files are not read; _test.go files are read by the
copy pass only and reported apart. --std adds the standard library's crypto,
encoding/asn1 and encoding/pem as reference trees; --shadow adds others (a
golang.org/x/crypto checkout, say).

Exit status: 0 no copy, no candidate cluster and no omitted anchor, 1 one of
those, 2 at least one tree could not be read or compared (never "clean"). The
report also counts the groups of shared anchors under --min-score.`

func stdTrees() ([]copycheck.FleetRepo, error) {
	b, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		return nil, fmt.Errorf("go env GOROOT: %w", err)
	}
	src := filepath.Join(strings.TrimSpace(string(b)), "src")
	var out []copycheck.FleetRepo
	for _, p := range []string{"crypto", "encoding/asn1", "encoding/pem"} {
		out = append(out, copycheck.FleetRepo{Name: "std:" + p, Dir: filepath.Join(src, filepath.FromSlash(p)), Shadow: true})
	}
	return out, nil
}

func repoArg(s string, shadow bool) copycheck.FleetRepo {
	name, dir, ok := strings.Cut(s, "=")
	if !ok {
		dir = s
		abs, err := filepath.Abs(s)
		if err != nil {
			abs = s
		}
		name = filepath.Base(abs)
	}
	return copycheck.FleetRepo{Name: name, Dir: dir, Shadow: shadow}
}

func fleetCmd() *cobra.Command {
	c := cli.New("fleet", "Work on several of our repositories at once", "")
	c.AddCommand(fleetCompareCmd())
	return c
}

func fleetCompareCmd() *cobra.Command {
	var (
		asJSON, std bool
		shadows     []string
		o           = copycheck.DefaultFleetOptions()
	)
	c := cli.New("compare [flags] dir|name=dir...", "Find what two repositories both implement", fleetLong)
	c.Args = cobra.ArbitraryArgs
	c.RunE = func(cmd *cobra.Command, args []string) error {
		o.Repos = nil
		for _, a := range args {
			o.Repos = append(o.Repos, repoArg(a, false))
		}
		for _, s := range shadows {
			o.Repos = append(o.Repos, repoArg(s, true))
		}
		if std {
			t, err := stdTrees()
			if err != nil {
				return cli.Unanswerable("%v", err)
			}
			o.Repos = append(o.Repos, t...)
		}
		rep, err := copycheck.CompareFleet(o)
		if err != nil {
			return cli.Unanswerable("%v", err)
		}
		out := cli.Out(cmd)
		if asJSON {
			enc := json.NewEncoder(out)
			enc.SetIndent("", " ")
			if err := enc.Encode(rep); err != nil {
				return cli.Unanswerable("%v", err)
			}
		} else {
			printFleet(out, rep)
		}
		switch {
		case len(rep.Unread) > 0:
			return cli.Unanswerable("%d tree(s) could not be read, first %s: %s", len(rep.Unread), rep.Unread[0].Repo, rep.Unread[0].Reason)
		case len(rep.Copies)+len(rep.Candidates)+len(rep.Omitted) > 0:
			return &cli.Exit{Code: 1}
		}
		return nil
	}
	f := c.Flags()
	f.BoolVar(&asJSON, "json", false, "print the report as JSON")
	f.BoolVar(&std, "std", false, "compare with the standard library's crypto, encoding/asn1 and encoding/pem too")
	f.StringArrayVar(&shadows, "shadow", nil, "reference tree, dir or name=dir (repeatable)")
	f.IntVar(&o.MinTokens, "min-tokens", o.MinTokens, "normalised tokens that make a copied block")
	f.Float64Var(&o.MinSim, "min-sim", o.MinSim, "similarity (0..1) a block needs")
	f.IntVar(&o.ShapeK, "shape-k", o.ShapeK, "shape fingerprint window, in tokens")
	f.IntVar(&o.ShapeW, "shape-w", o.ShapeW, "shape winnowing window")
	f.IntVar(&o.MaxSpread, "max-spread", o.MaxSpread, "above this many packages, list a shared anchor as omitted instead of clustering it")
	f.Float64Var(&o.MinScore, "min-score", o.MinScore, "evidence weight a candidate cluster needs")
	return c
}

func printFleet(w io.Writer, rep *copycheck.FleetReport) {
	for _, u := range rep.Unread {
		fmt.Fprintf(w, "UNREAD %s: %s\n", u.Repo, u.Reason)
	}
	for _, b := range rep.Copies {
		tag, size := "", fmt.Sprintf("%d tokens, similarity %.0f%%", b.Tokens, b.Similarity*100)
		if b.Kind == "table" {
			size = fmt.Sprintf("%d numbers", b.Numbers)
		}
		if b.Test {
			tag = " [test]"
		}
		fmt.Fprintf(w, "COPY %s%s: %s\n", b.Kind, tag, size)
		for _, l := range b.Locations {
			fmt.Fprintf(w, "    %s %s:%d-%d\n", l.Repo, l.File, l.Start, l.End)
		}
	}
	for _, c := range rep.Candidates {
		var as []string
		for _, a := range c.Anchors {
			as = append(as, a.Kind+" "+a.Value)
		}
		if len(as) > 12 {
			as = append(as[:12], fmt.Sprintf("and %d more", len(as)-12))
		}
		fmt.Fprintf(w, "CANDIDATE (score %.1f): %s\n", c.Score, strings.Join(as, "; "))
		for _, m := range c.Members {
			var ev []string
			for i, l := range m.Evidence {
				if i == 4 {
					ev = append(ev, "...")
					break
				}
				ev = append(ev, fmt.Sprintf("%s:%d", l.File, l.Start))
			}
			fmt.Fprintf(w, "    %s %s (%s)\n", m.Repo, m.Package, strings.Join(ev, " "))
		}
	}
	for _, a := range rep.Omitted {
		fmt.Fprintln(w, "OMITTED, too widely shared to cluster: "+a)
	}
	fmt.Fprintf(w, "%d group(s) of shared anchors under the score, not listed\n", rep.Weak)
	for _, r := range rep.Read {
		fmt.Fprintf(w, "read: %s, %d files (%d tests), %d generated skipped\n", r.Repo, r.Files, r.TestFiles, r.Generated)
	}
	fmt.Fprintf(w, "copycheck fleet: %d copied block(s), %d candidate cluster(s), %d unread\n", len(rep.Copies), len(rep.Candidates), len(rep.Unread))
	fmt.Fprintln(w, "note: "+rep.Note)
}
