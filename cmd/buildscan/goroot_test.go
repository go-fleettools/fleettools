// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// gorootClone is a clone shaped like a Go toolchain fork: src/make.bash,
// src/cmd/dist, a VERSION file, bin/ ignored as upstream ignores it.
func gorootClone(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell shim")
	}
	dir := newClone(t, true)
	write(t, dir, "src/make.bash", "#!/bin/sh\n")
	write(t, dir, "src/cmd/dist/main.go", "package main\n")
	write(t, dir, "VERSION", "go1.27\n")
	write(t, dir, ".gitignore", "/bin/\n/called\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "goroot")
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	return dir
}

// builtGo writes dir/bin/go: a shim that records GOROOT and its arguments in
// dir/called, so a test can tell it was the one run.
func builtGo(t *testing.T, dir string) string {
	t.Helper()
	script := "#!/bin/sh\necho \"GOROOT=$GOROOT $*\" >> '" + filepath.Join(dir, "called") + "'\nexit 0\n"
	p := filepath.Join(dir, "bin", "go")
	write(t, dir, "bin/go", script)
	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// hostGoFails puts a `go` on PATH that fails every call: the host toolchain
// does not know the fork's GOOS/GOARCH.
func hostGoFails(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	write(t, bin, "go", "#!/bin/sh\necho 'unsupported GOOS/GOARCH pair tamago/s390x' >&2\nexit 2\n")
	if err := os.Chmod(filepath.Join(bin, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestIsGoroot(t *testing.T) {
	d := t.TempDir()
	if isGoroot(d) {
		t.Fatal("an empty directory is not a GOROOT")
	}
	write(t, d, "src/make.bash", "")
	if isGoroot(d) {
		t.Fatal("src/make.bash alone is not a GOROOT")
	}
	write(t, d, "src/cmd/dist/main.go", "package main\n")
	if !isGoroot(d) {
		t.Fatal("src/make.bash plus src/cmd/dist is a GOROOT")
	}
}

func TestVetOfAGorootUsesItsOwnBinGo(t *testing.T) {
	dir := gorootClone(t)
	builtGo(t, dir)
	hostGoFails(t)
	var out, errOut bytes.Buffer
	run([]string{"--dir", dir, "--vet", "--goroot-checkout"}, &out, &errOut)
	called, err := os.ReadFile(filepath.Join(dir, "called"))
	if err != nil {
		t.Fatalf("the checkout's bin/go was never called: %v\n%s", err, errOut.String())
	}
	if !strings.Contains(string(called), "GOROOT="+dir+" ") {
		t.Errorf("bin/go ran without GOROOT=%s: %q", dir, called)
	}
	if !strings.Contains(errOut.String(), "GOROOT checkout: vetting with "+filepath.Join(dir, "bin", "go")) {
		t.Errorf("the run does not say which toolchain it used:\n%s", errOut.String())
	}
	if strings.Contains(out.String(), "does not compile") {
		t.Errorf("the vet failed although bin/go passes:\n%s", out.String())
	}
}

func TestVetOfAGorootWithoutBinGoIsRefusedLoudly(t *testing.T) {
	dir := gorootClone(t)
	hostGoFails(t)
	var out, errOut bytes.Buffer
	run([]string{"--dir", dir, "--vet", "--goroot-checkout", "--fail"}, &out, &errOut)
	const line = "GOROOT checkout without a built toolchain: run src/make.bash, then push"
	all := out.String() + errOut.String()
	if !strings.Contains(all, line) {
		t.Fatalf("the loud line is missing:\n%s", all)
	}
	// In the REPORT too (the failure the gate and --fail read), not only on stderr:
	// the vet must not have gone on to run a bin/go that is not there.
	if !strings.Contains(out.String(), line) {
		t.Fatalf("the report does not carry the refusal:\n%s", out.String())
	}
	if strings.Contains(out.String(), "unsupported GOOS/GOARCH") || strings.Contains(out.String(), "fork/exec") {
		t.Fatalf("the vet ran something after the refusal:\n%s", out.String())
	}
	if strings.Contains(errOut.String(), "recorded a vet pass") {
		t.Fatalf("a pass was recorded without a toolchain:\n%s", errOut.String())
	}
}

// A bin/go built for another OS or architecture (a Docker-built linux/arm64
// toolchain on a darwin host) cannot run here. It is refused loudly, naming the
// binary and the error: never replaced by the host go, never a pass.
func TestABinGoThatCannotRunHereIsRefusedNamingItAndNeverFallsBack(t *testing.T) {
	dir := gorootClone(t)
	p := filepath.Join(dir, "bin", "go")
	write(t, dir, "bin/go", "\x7fELF this is not a binary this host can execute\n")
	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(time.Minute)
	if err := os.Chtimes(p, now, now); err != nil {
		t.Fatal(err)
	}
	// A host go that would PASS: a fallback to it would make the vet pass.
	bin := t.TempDir()
	write(t, bin, "go", "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(filepath.Join(bin, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var out, errOut bytes.Buffer
	run([]string{"--dir", dir, "--vet", "--goroot-checkout", "--fail"}, &out, &errOut)
	if !strings.Contains(out.String(), p) || !strings.Contains(out.String(), "exec format error") {
		t.Fatalf("the refusal does not name the binary and the error:\n%s", out.String())
	}
	if strings.Contains(errOut.String(), "recorded a vet pass") || strings.Contains(out.String(), "go vet passed") {
		t.Fatalf("a pass was recorded with a toolchain that cannot run:\n%s%s", out.String(), errOut.String())
	}
}

func TestABinGoThatLeavesTheCheckoutIsRefused(t *testing.T) {
	dir := gorootClone(t)
	outside := t.TempDir()
	write(t, outside, "go", "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(filepath.Join(outside, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "go"), filepath.Join(dir, "bin", "go")); err != nil {
		t.Fatal(err)
	}
	if _, why := gorootToolchain(dir); !strings.Contains(why, "outside the checkout") {
		t.Fatalf("a symlinked bin/go was accepted: %q", why)
	}
}

func TestBinGoThatIsAbsentDanglingADirectoryOrNotExecutableIsRefused(t *testing.T) {
	dir := gorootClone(t)
	if _, why := gorootToolchain(dir); why != gorootNoToolchain {
		t.Errorf("absent: %q", why)
	}
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "bin", "go")
	if err := os.Symlink(filepath.Join(dir, "nowhere"), p); err != nil {
		t.Fatal(err)
	}
	if _, why := gorootToolchain(dir); why != gorootNoToolchain {
		t.Errorf("dangling: %q", why)
	}
	os.Remove(p)
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, why := gorootToolchain(dir); !strings.Contains(why, "not an executable") {
		t.Errorf("a directory: %q", why)
	}
	os.Remove(p)
	write(t, dir, "bin/go", "#!/bin/sh\n")
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, why := gorootToolchain(dir); !strings.Contains(why, "not an executable") {
		t.Errorf("not executable: %q", why)
	}
}

func TestIsGorootNeedsARegularMakeBashAndADistDirectory(t *testing.T) {
	d := t.TempDir()
	write(t, d, "src/cmd/dist/main.go", "package main\n")
	if err := os.Mkdir(filepath.Join(d, "src", "make.bash"), 0o755); err != nil {
		t.Fatal(err)
	}
	if isGoroot(d) {
		t.Error("a make.bash directory is not a GOROOT")
	}
	os.Remove(filepath.Join(d, "src", "make.bash"))
	write(t, d, "src/make.bash", "")
	os.RemoveAll(filepath.Join(d, "src", "cmd", "dist"))
	write(t, d, "src/cmd/dist", "a file")
	if isGoroot(d) {
		t.Error("a dist FILE is not a GOROOT")
	}
}

func TestAnnounceGorootSpeaksOnlyForAGoroot(t *testing.T) {
	plain := newClone(t, true)
	var b bytes.Buffer
	announceGoroot(&b, plain, true)
	announceGoroot(&b, plain, false)
	if b.Len() != 0 {
		t.Errorf("a plain repository was announced: %q", b.String())
	}
	dir := gorootClone(t)
	announceGoroot(&b, dir, true)
	if !strings.Contains(b.String(), gorootNoToolchain) {
		t.Errorf("a GOROOT without bin/go was not announced loudly: %q", b.String())
	}
	b.Reset()
	announceGoroot(&b, dir, false)
	if !strings.Contains(b.String(), "NOT executed") || !strings.Contains(b.String(), "--goroot-checkout") {
		t.Errorf("a GOROOT without the flag was not announced as left alone: %q", b.String())
	}
	b.Reset()
	future(t, builtGo(t, dir))
	announceGoroot(&b, dir, true)
	if !strings.Contains(b.String(), "vetting with "+filepath.Join(dir, "bin", "go")) {
		t.Errorf("the toolchain in use was not named: %q", b.String())
	}
}

func TestGorootHitsCountsTheRangeAndReadsNothingFromAnEmptyOne(t *testing.T) {
	dir := gorootClone(t)
	if h, err := gorootHits(dir, "HEAD"); h != nil || err != nil {
		t.Errorf("an empty range gave hits: %v %v", h, err)
	}
	if h, err := gorootHits(dir, "no-such-revision"); h != nil || err == nil {
		t.Errorf("an unreadable range must be an error, not a silence: %v %v", h, err)
	}
	commit(t, dir, "src/a.s", "x\n")
	h, err := gorootHits(dir, "HEAD~1")
	if err != nil || len(h) != 1 || !strings.HasPrefix(h[0], "1 changed file(s)") {
		t.Errorf("hits = %v %v", h, err)
	}
}

// Freshness is not judged: a bin/go older than the last commit (a README
// commit, or older commits checked out) is the user's statement that it was built.
func TestAnOlderBinGoIsNotRefusedForItsAge(t *testing.T) {
	dir := gorootClone(t)
	p := builtGo(t, dir)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	if tool, why := gorootToolchain(dir); why != "" || tool != p {
		t.Fatalf("an older bin/go was refused: %q %q", tool, why)
	}
}

// A relative --dir ("." and "fork") must reach the toolchain.
func TestARelativeDirReachesTheCheckoutsToolchain(t *testing.T) {
	for _, rel := range []string{".", "fork"} {
		dir := gorootClone(t)
		builtGo(t, dir)
		parent := filepath.Dir(dir)
		name := filepath.Base(dir)
		arg := rel
		wd := dir
		if rel == "fork" {
			wd = parent
			arg = name
		}
		t.Chdir(wd)
		var out, errOut bytes.Buffer
		run([]string{"--dir", arg, "--vet", "--goroot-checkout", "--fail"}, &out, &errOut)
		called, err := os.ReadFile(filepath.Join(dir, "called"))
		if err != nil {
			t.Fatalf("--dir %s: bin/go never ran: %v\n%s%s", arg, err, out.String(), errOut.String())
		}
		if !strings.Contains(string(called), "GOROOT="+dir+" ") {
			t.Errorf("--dir %s: GOROOT is not absolute: %q", arg, called)
		}
		if strings.Contains(out.String(), "no such file") {
			t.Errorf("--dir %s: %s", arg, out.String())
		}
	}
}

// What is vetted is what the toolchain's CI vets: `vet std` run from src/, never
// every module under the root (misc, generators, src/cmd).
func TestAGorootIsVetWithVetStdFromSrcNotModuleByModule(t *testing.T) {
	dir := gorootClone(t)
	write(t, dir, "misc/go.mod", "module misc\n\ngo 1.27\n")
	write(t, dir, "misc/x.go", "package misc\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "misc")
	write(t, dir, "bin/go", "#!/bin/sh\necho \"$PWD $*\" >> '"+filepath.Join(dir, "called")+"'\nexit 0\n")
	exe(t, filepath.Join(dir, "bin", "go"))
	var out, errOut bytes.Buffer
	run([]string{"--dir", dir, "--vet", "--goroot-checkout", "--fail"}, &out, &errOut)
	b, err := os.ReadFile(filepath.Join(dir, "called"))
	if err != nil {
		t.Fatalf("never ran: %v\n%s", err, errOut.String())
	}
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l != filepath.Join(dir, "src")+" vet std" {
			t.Errorf("unexpected invocation %q", l)
		}
	}
}

// A GOOS the fork refuses on this host for want of GOOSPKG is NOT JUDGED, said
// once, loudly, from the checkout's source and the host (never from what go
// prints); it is not a failure, not a faked pass, and NO pass is recorded: a
// record is a verdict on every required pair. (386 is a pair the fork carries no
// runtime/goos for on any host, so the test reads the same on linux and darwin.)
func TestAGoosNeedingGoospkgIsSaidNotJudgedAndNothingIsRecorded(t *testing.T) {
	dir := gorootClone(t)
	write(t, dir, ".github/workflows/ci.yml", "name: ci\non: [push]\njobs:\n  b:\n    runs-on: ubuntu-latest\n    steps:\n    - run: GOOS=tamago GOARCH=386 ./bin/go vet std\n")
	write(t, dir, "src/cmd/go/internal/goos/goos.go", "package goos\n\n// go: GOOS %s unsupported without external GOOSPKG on %s/%s\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "ci")
	t.Setenv("GOOSPKG", "")
	write(t, dir, "bin/go", "#!/bin/sh\nif [ \"$GOOS\" = tamago ]; then echo 'the shim must never be asked for tamago' >&2; exit 1; fi\nexit 0\n")
	exe(t, filepath.Join(dir, "bin", "go"))
	var out, errOut bytes.Buffer
	st := run([]string{"--dir", dir, "--vet", "--goroot-checkout", "--fail"}, &out, &errOut)
	if !strings.Contains(errOut.String(), "NOT JUDGED: tamago/386") {
		t.Fatalf("no loud NOT JUDGED line:\n%s", errOut.String())
	}
	if strings.Contains(out.String(), "does not compile") || st != 0 {
		t.Fatalf("a GOOSPKG refusal was reported as a failure (status %d):\n%s", st, out.String())
	}
	if !strings.Contains(errOut.String(), "recorded a vet pass") || !strings.Contains(errOut.String(), "; NOT JUDGED: tamago/386 (GOOSPKG)") {
		t.Fatalf("the record line does not carry the unjudged pair:\n%s", errOut.String())
	}
	if strings.Contains(out.String(), "passed under all") || !strings.Contains(out.String(), "go vet passed under ") ||
		!strings.Contains(out.String(), "; NOT JUDGED: tamago/386 (GOOSPKG)") {
		t.Fatalf("the report does not say K of N with the unjudged pair:\n%s", out.String())
	}
	rec, ok, err := lookupRecord(git(t, dir, "rev-parse", "HEAD^{tree}"))
	if err != nil || !ok {
		t.Fatalf("no record: %v", err)
	}
	if len(rec.Unjudged) != 1 || rec.Unjudged[0] != "tamago/386" {
		t.Fatalf("Unjudged = %v, want [tamago/386]", rec.Unjudged)
	}
	for _, c := range rec.Configs {
		if strings.HasPrefix(c, "tamago/386 ") {
			t.Fatalf("the unjudged pair is listed among the passed: %q", c)
		}
	}
}

// A pair the workflows name twice, or that is the host's own, runs once.
func TestADuplicatePairRunsOnce(t *testing.T) {
	dir := gorootClone(t)
	host := "GOOS=" + runtime.GOOS + " GOARCH=" + runtime.GOARCH
	other := "GOOS=linux GOARCH=riscv64"
	if runtime.GOOS == "linux" && runtime.GOARCH == "riscv64" {
		other = "GOOS=linux GOARCH=s390x"
	}
	commit(t, dir, ".github/workflows/dup.yml", "jobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n"+
		"      - run: "+host+" go vet ./...\n      - run: "+other+" go vet ./...\n      - run: "+other+" go test ./...\n")
	write(t, dir, "bin/go", "#!/bin/sh\necho run >> '"+filepath.Join(dir, "called")+"'\nexit 0\n")
	exe(t, filepath.Join(dir, "bin", "go"))
	var out, errOut bytes.Buffer
	run([]string{"--dir", dir, "--vet", "--goroot-checkout", "--fail"}, &out, &errOut)
	b, _ := os.ReadFile(filepath.Join(dir, "called"))
	// host, the base workflow's linux/amd64, and `other`: three distinct pairs.
	want := map[string]bool{}
	for _, p := range []string{runtime.GOOS + "/" + runtime.GOARCH, "linux/amd64", strings.NewReplacer("GOOS=", "", " GOARCH=", "/").Replace(other)} {
		want[p] = true
	}
	if n := strings.Count(string(b), "\n"); n != len(want) {
		t.Fatalf("the toolchain ran %d time(s), want %d (%v):\n%s%s", n, len(want), want, out.String(), errOut.String())
	}
}

// The refusal is never read from go's output: a toolchain that prints the GOOSPKG
// sentence, or a compile error in a file whose NAME holds it, is a failure.
func TestTheGoospkgSentenceInGosOutputNeverSilencesAFailure(t *testing.T) {
	for _, body := range []string{
		"echo 'go: GOOS=tamago is unsupported without external GOOSPKG' >&2",
		"echo './unsupported without external GOOSPKG.go:3:1: undefined: x' >&2",
	} {
		dir := gorootClone(t)
		write(t, dir, "bin/go", "#!/bin/sh\n"+body+"\nexit 1\n")
		exe(t, filepath.Join(dir, "bin", "go"))
		var out, errOut bytes.Buffer
		st := run([]string{"--dir", dir, "--vet", "--goroot-checkout", "--fail"}, &out, &errOut)
		if st != 1 || !strings.Contains(out.String(), "does not compile") || strings.Contains(errOut.String(), "recorded a vet pass") {
			t.Fatalf("%s: status %d\n%s%s", body, st, out.String(), errOut.String())
		}
	}
}

// Beyond maxGorootPairs the checkout's toolchain is not run at all.
func TestMoreThanTheCapOfPairsRunsNothing(t *testing.T) {
	dir := gorootClone(t)
	var b strings.Builder
	b.WriteString("jobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n")
	for i := 0; i < maxGorootPairs+5; i++ {
		b.WriteString("      - run: GOOS=os" + string(rune('a'+i%26)) + string(rune('a'+i/26)) + " GOARCH=amd64 go vet ./...\n")
	}
	commit(t, dir, ".github/workflows/many.yml", b.String())
	builtGo(t, dir)
	var out, errOut bytes.Buffer
	st := run([]string{"--dir", dir, "--vet", "--goroot-checkout", "--fail"}, &out, &errOut)
	if called, _ := os.ReadFile(filepath.Join(dir, "called")); len(called) != 0 {
		t.Fatalf("the toolchain ran %d time(s) beyond the cap", strings.Count(string(called), "\n"))
	}
	if st != 1 || !strings.Contains(out.String(), "distinct GOOS/GOARCH pairs") {
		t.Fatalf("status %d\n%s%s", st, out.String(), errOut.String())
	}
}

// One execution of the checkout's toolchain has a deadline.
func TestAToolchainThatNeverEndsIsKilledAtItsDeadline(t *testing.T) {
	old := gorootExecTimeout
	gorootExecTimeout = 300 * time.Millisecond
	defer func() { gorootExecTimeout = old }()
	dir := gorootClone(t)
	write(t, dir, "bin/go", "#!/bin/sh\nsleep 30\n")
	exe(t, filepath.Join(dir, "bin", "go"))
	start := time.Now()
	var out, errOut bytes.Buffer
	st := run([]string{"--dir", dir, "--vet", "--goroot-checkout", "--fail"}, &out, &errOut)
	if time.Since(start) > 15*time.Second || st != 1 {
		t.Fatalf("not killed at its deadline: status %d after %v\n%s", st, time.Since(start), out.String())
	}
}

// A real failure of std under the checkout's toolchain is a failure.
func TestAStdVetFailureOfTheCheckoutsToolchainIsAFailure(t *testing.T) {
	dir := gorootClone(t)
	write(t, dir, "bin/go", "#!/bin/sh\necho 'vet: src/x.go:1: bad' >&2\nexit 1\n")
	exe(t, filepath.Join(dir, "bin", "go"))
	var out, errOut bytes.Buffer
	st := run([]string{"--dir", dir, "--vet", "--goroot-checkout", "--fail"}, &out, &errOut)
	if st != 1 || !strings.Contains(out.String(), "bad") || strings.Contains(errOut.String(), "recorded a vet pass") {
		t.Fatalf("status %d\n%s%s", st, out.String(), errOut.String())
	}
}

// The refusal must not depend on the file mix: a push that changes only an
// assembly file (the real case) is as unjudged as one that changes Go.
func TestAGorootPushIsRefusedWhateverTheFilesAre(t *testing.T) {
	for _, rel := range []string{"src/runtime/sys_tamago_s390x.s", ".github/workflows/build.yml", "src/runtime/notes.go"} {
		dir := gorootClone(t)
		body := "x\n"
		if strings.HasSuffix(rel, ".go") {
			body = "package runtime\n" // neutral Go: only the GOROOT rule can refuse it
		}
		commit(t, dir, rel, body)
		d := decide(pushOf(dir))
		if !d.deny || !strings.Contains(d.reason, "GOROOT checkout") {
			t.Errorf("%s: a GOROOT push was not refused for want of a vet: %+v", rel, d)
		}
	}
	dir := gorootClone(t)
	builtGo(t, dir)
	commit(t, dir, "src/runtime/sys_tamago_s390x.s", "x\n")
	now := time.Now().Add(time.Minute)
	_ = os.Chtimes(filepath.Join(dir, "bin", "go"), now, now)
	var o, e bytes.Buffer
	run([]string{"--dir", dir, "--vet", "--goroot-checkout"}, &o, &e)
	if !strings.Contains(e.String(), "recorded a vet pass") {
		t.Fatalf("no record: %s", e.String())
	}
	if d := decide(pushOf(dir)); d.deny {
		t.Errorf("refused after a vet with the checkout's toolchain: %+v", d)
	}
}

// Only a toolchain whose goos.go carries the refusal needs a GOOSPKG: one without
// that sentence, or without the file, refuses nothing and is judged.
func TestGooSPKGIsNeededOnlyWhereTheToolchainSaysSo(t *testing.T) {
	t.Setenv("GOOSPKG", "")
	dir := t.TempDir()
	if gooSPKGNeeded(dir, "tamago", "386") {
		t.Fatal("no goos.go, yet a GOOSPKG was demanded")
	}
	write(t, dir, "src/cmd/go/internal/goos/goos.go", "package goos\n")
	if gooSPKGNeeded(dir, "tamago", "386") {
		t.Fatal("a goos.go without the refusal, yet a GOOSPKG was demanded")
	}
	write(t, dir, "src/cmd/go/internal/goos/goos.go", "package goos\n// unsupported without external GOOSPKG\n")
	if !gooSPKGNeeded(dir, "tamago", "386") {
		t.Fatal("a goos.go with the refusal was judged runnable")
	}
	t.Setenv("GOOSPKG", "/x")
	if gooSPKGNeeded(dir, "tamago", "386") {
		t.Fatal("a GOOSPKG was set, yet it was demanded")
	}
}
