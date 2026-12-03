package main

import (
	"bytes"
	"strings"
	"testing"
)

// The fresh redeclaration of TestZZ12, but the type and its charge method are
// in two files: the charge sits in an untouched, constrained file (exempt), the
// fresh type in a new file that, read ALONE, has no charge (not counting).
func TestFreshTypeWithChargeInConstrainedTwinIsDenied(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/a.go":           "package a\n\n" + r11budget + r12pad,
		"a/spend_linux.go": "//go:build linux\n\npackage a\n\nfunc (b *Budget) Spend(n int) error { b.used += n; return nil }\n",
		"a/keep.go":        "package a\n\nfunc Keep() {}\n",
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	r7git(t, repo, "rm", "-q", "a/a.go")
	if err := writeFile(repo, "c/a.go", "package c\n\n"+r11budget+r12pad); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "a/again.go", "package a\n\ntype Budget struct{ used int }\n"); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "move Budget to c, write a fresh Budget type in a")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("fresh type + charge in a constrained twin: allowed\nout=%q\n%.900s", out, e)
	}
}

// Round 16: a new file the go tool never builds by default (tools tag), which
// does not parse, beside a fresh per-item loop in a itself and a split into c.
func TestUnparsableToolsFileDoesNotHideARedeclaredLoop(t *testing.T) {
	loop := readTestdata(t, "loop/loop.go")
	repo := repoWith(t, map[string]string{
		"a/a.go":    "package a\n\n" + r11budget + r12pad,
		"a/keep.go": "package a\n\nfunc Keep() {}\n",
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	r7git(t, repo, "rm", "-q", "a/a.go")
	if err := writeFile(repo, "c/a.go", "package c\n\n"+r11budget+r12pad); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "a/again.go", "package a\n\n"+r11budget); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "a/tools.go", "//go:build tools\n\npackage a\n\nfunc (\n"); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "a/loop.go", strings.Replace(loop, "package loop", "package a", 1)); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "fresh redeclare + per-item loop in a, hidden by an unparsable tools file")
	_, out, e := hookRun(t, repo, "gitpush origin HEAD")
	if !strings.Contains(out, `"deny"`) {
		t.Errorf("allowed: out=%q\n%.1200s", out, e)
	}
}

// A usage error under --hook must not be exit 2.
func TestHookUsageErrorIsNeverExitTwo(t *testing.T) {
	for _, args := range [][]string{{"--hook", "--bogus"}, {"--hook=maybe"}, {"--hook", "--rules"}} {
		var o, e bytes.Buffer
		if code := run(args, &o, &e); code == 2 {
			t.Errorf("%v: exit 2 (blocks every session): %q", args, e.String())
		}
	}
}

// An unreadable split source must not cost the refusal of an unrelated rule.
func TestUnparsableSplitSourceKeepsUnrelatedRefusals(t *testing.T) {
	loop := readTestdata(t, "loop/loop.go")
	repo := repoWith(t, map[string]string{
		"a/a.go":    "package a\n\n" + r11budget + r12pad,
		"a/keep.go": "package a\n\nfunc Keep() {}\n",
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	r7git(t, repo, "rm", "-q", "a/a.go")
	if err := writeFile(repo, "c/a.go", "package c\n\n"+r11budget+r12pad); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "a/gen.go", "//go:build ignore\n\npackage a\n\nfunc (\n"); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "d/loop.go", loop); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "split + unparsable ignored file + a per-item loop")
	_, out, e := hookRun(t, repo, "gitpush origin HEAD")
	t.Logf("out=%q\nerr=%.1200s", out, e)
	if !strings.Contains(out, `"deny"`) {
		t.Errorf("the per-item refusal in d was lost")
	}
}
