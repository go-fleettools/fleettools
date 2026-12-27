package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// publishCI commits a workflow and makes it the default branch's.
func publishCI(t *testing.T, dir, ci string) {
	t.Helper()
	commit(t, dir, ".github/workflows/ci.yml", ci)
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
}

// ciLoader is cloud-boot/loader's shape: one module per matrix entry, each
// vetted in its own directory with the unsafeptr check off.
const ciLoader = `jobs:
  go:
    runs-on: ubuntu-latest
    strategy:
      matrix:
        mod: [mmio]
    steps:
      - name: vet
        working-directory: cmd/${{ matrix.mod }}
        run: go vet -unsafeptr=false ./...
`

const mmioGo = "package main\n\nimport \"unsafe\"\n\nfunc at(u uintptr) unsafe.Pointer { return unsafe.Pointer(u) }\n\nfunc main() { _ = at(1) }\n"

const printfGo = "package main\n\nimport \"fmt\"\n\nfunc bad() { fmt.Printf(\"%d\", \"x\") }\n"

// mmioClone is a clone whose branch adds a module that only passes vet with
// unsafeptr off; published is the default branch's workflow.
func mmioClone(t *testing.T, published string) string {
	t.Helper()
	dir := newClone(t, false)
	publishCI(t, dir, published)
	write(t, dir, "cmd/mmio/go.mod", "module example.test/mmio\n\ngo 1.27\n")
	commit(t, dir, "cmd/mmio/main.go", mmioGo)
	return dir
}

func TestVetUsesTheWholeTreeFlagsOfTheDefaultBranch(t *testing.T) {
	msg := vetRun(t, mmioClone(t, ciLoader))
	if !strings.Contains(msg, "recorded a vet pass") {
		t.Fatalf("the CI's own flag was not honoured: %q", msg)
	}
	if !strings.Contains(msg, "module cmd/mmio is vetted with -unsafeptr=false, as the CI on origin/") {
		t.Fatalf("the flags used are not reported: %q", msg)
	}
}

func TestVetStillFailsOnAFindingTheWholeTreeFlagDoesNotCover(t *testing.T) {
	dir := mmioClone(t, ciLoader)
	commit(t, dir, "cmd/mmio/bad.go", printfGo)
	if msg := vetRun(t, dir); strings.Contains(msg, "recorded a vet pass") {
		t.Fatalf("a printf finding passed because unsafeptr is off: %q", msg)
	}
}

// ⛔ The pushed branch must not be able to loosen its own vet.
func TestVetIgnoresAWholeTreeFlagOnlyThePushedBranchHas(t *testing.T) {
	dir := mmioClone(t, strings.Replace(ciLoader, " -unsafeptr=false", "", 1))
	commit(t, dir, ".github/workflows/ci.yml", ciLoader)
	write(t, dir, ".github/workflows/other.yml", ciLoader)
	msg := vetRun(t, dir)
	if strings.Contains(msg, "recorded a vet pass") || strings.Contains(msg, "is vetted with") {
		t.Fatalf("a flag that the default branch does not have was honoured: %q", msg)
	}
}

// The package-by-package retry keeps the flags.
func TestVetEachPackageKeepsTheWholeTreeFlags(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "go.mod", "module example.test\n\ngo 1.27\n")
	write(t, dir, "main.go", mmioGo)
	c := config{goos: "linux", goarch: "amd64", tests: true, pkgs: []string{"."}}
	c.off = []string{"-unsafeptr=false"}
	if b, err := vetEachPackage(c, dir, nil, nil); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	// A `go test` lane runs go test's checks, not what a vet line leaves off.
	c.testOnly = true
	write(t, dir, "bad.go", printfGo)
	c.off = []string{"-printf=false"}
	if _, err := vetEachPackage(c, dir, nil, nil); err == nil {
		t.Fatal("a vet line's flag silenced a go test lane")
	}
}

// step is a workflow of one job with the given script.
func step(script string) string {
	return "jobs:\n  v:\n    steps:\n      - run: |\n          " + strings.ReplaceAll(script, "\n", "\n          ") + "\n"
}

func TestWholeTreeFlagsOfTheLines(t *testing.T) {
	const off = "go vet -unsafeptr=false ./..."
	for _, tc := range []struct {
		name string
		ci   []string
		want string
	}{
		{"whole tree", []string{step(off)}, "map[.:[-unsafeptr=false]]"},
		{"continued line", []string{step("go vet -unsafeptr=false \\\n./...")}, "map[.:[-unsafeptr=false]]"},
		{"comment", []string{step("# go vet ./...\n" + off)}, "map[.:[-unsafeptr=false]]"},
		{"go test -vet=off is not a vet", []string{step("go test -vet=off ./...\n" + off)}, "map[.:[-unsafeptr=false]]"},
		{"two lines agree on one", []string{step("go vet -unsafeptr=false -copylocks=false ./...\n" + off)}, "map[.:[-unsafeptr=false]]"},
		{"a plain lane wins", []string{step(off), step("go vet ./...")}, "map[]"},
		{"tags", []string{step("go vet -tags=false ./...")}, "map[]"},
		{"race", []string{step("go vet -race=false -unsafeptr=false ./...")}, "map[]"},
		{"a flag turned on", []string{step("go vet -unsafeptr=true ./...")}, "map[]"},
		{"named package", []string{step(off + "\ngo vet ./s")}, "map[]"},
		{"list form", []string{step(off), step("go vet $(go list ./... | grep -v /s)")}, "map[]"},
		{"environment prefix", []string{step(off), step("GOOS=js go vet ./...")}, "map[]"},
		{"or", []string{step(off + " || true")}, "map[]"},
		{"trailing comment", []string{step(off + " # why")}, "map[]"},
		{"another program", []string{step(off + "\n$GO vet ./...")}, "map[]"},
		{"make", []string{step(off), step("make vet")}, "map[]"},
		{"after a cd", []string{step("cd x\n" + off)}, "map[]"},
		{"go -C", []string{step(off), step("go -C x vet ./...")}, "map[]"},
		{"step condition", []string{"jobs:\n  v:\n    steps:\n      - if: false\n        run: " + off + "\n"}, "map[]"},
		{"job condition", []string{"jobs:\n  v:\n    if: false\n    steps:\n      - run: " + off + "\n"}, "map[]"},
		{"unparsable", []string{step(off), "jobs: [\n"}, "map[]"},
		{"unknown directory", []string{step(off), "jobs:\n  v:\n    steps:\n      - working-directory: ${{ inputs.d }}\n        run: go vet ./...\n"}, "map[]"},
		// An unknown directory may be any of them, not only one below the root.
		{"unknown directory beside another", []string{"jobs:\n  v:\n    steps:\n      - working-directory: a\n        run: " + off + "\n      - working-directory: ${{ inputs.d }}\n        run: go vet ./...\n"}, "map[]"},
		{"home directory beside another", []string{"jobs:\n  v:\n    steps:\n      - working-directory: a\n        run: " + off + "\n      - working-directory: ~/w\n        run: go vet ./...\n"}, "map[]"},
		{"absolute directory", []string{step(off), "jobs:\n  v:\n    steps:\n      - working-directory: /w\n        run: go vet ./...\n"}, "map[]"},
		{"directory outside", []string{step(off), "jobs:\n  v:\n    steps:\n      - working-directory: ../w\n        run: go vet ./...\n"}, "map[]"},
		{"unknown matrix value in the line", []string{step("go vet ${{ matrix.f }} ./...")}, "map[]"},
		{"job default directory", []string{"jobs:\n  v:\n    defaults:\n      run:\n        working-directory: ./a/\n    steps:\n      - run: " + off + "\n"}, "map[a:[-unsafeptr=false]]"},
		{"workflow default directory", []string{"defaults:\n  run:\n    working-directory: w\njobs:\n  v:\n    steps:\n      - run: " + off + "\n"}, "map[w:[-unsafeptr=false]]"},
		{"a doubt below reaches up within the module", []string{step(off), "jobs:\n  v:\n    steps:\n      - working-directory: a\n        run: go vet ./s\n"}, "map[]"},
		{"a plain vet below reaches up", []string{step(off), "jobs:\n  v:\n    steps:\n      - working-directory: a/b\n        run: go vet ./...\n"}, "map[]"},
		{"a plain vet above reaches down", []string{step("go vet ./..."), "jobs:\n  v:\n    steps:\n      - working-directory: a\n        run: " + off + "\n"}, "map[]"},
		{"a plain vet beside does not", []string{"jobs:\n  v:\n    steps:\n      - working-directory: a\n        run: " + off + "\n      - working-directory: ab\n        run: go vet ./...\n"}, "map[a:[-unsafeptr=false]]"},
		{"go test -vet=all", []string{step(off), step("go test -vet=all ./...")}, "map[]"},
		{"go test -vet all", []string{step(off), step("go test -vet all ./...")}, "map[]"},
		{"go test -vet with a list", []string{step(off), step("go test -vet='off,printf' ./...")}, "map[]"},
		{"go test --vet=atomic", []string{step(off), step("go test --vet=atomic ./...")}, "map[]"},
		{"go test -vet \"off\"", []string{step(off), step("go test -vet \"off\" ./...")}, "map[.:[-unsafeptr=false]]"},
		{"a comment ending in a backslash", []string{step(off + "\n# the strict one \\\ngo vet ./s")}, "map[]"},
		{"a doubt above reaches down", []string{step("go vet ./a/s"), "jobs:\n  v:\n    steps:\n      - working-directory: a\n        run: " + off + "\n"}, "map[]"},
		{"a doubt covers its directory and below", []string{"jobs:\n  v:\n    steps:\n      - working-directory: a\n        run: go vet ./s\n      - working-directory: a\n        run: " + off + "\n      - working-directory: a/b\n        run: " + off + "\n      - working-directory: ab\n        run: " + off + "\n"}, "map[ab:[-unsafeptr=false]]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := newClone(t, false)
			for i, ci := range tc.ci {
				write(t, dir, fmt.Sprintf(".github/workflows/%d.yml", i), ci)
			}
			write(t, dir, ".github/workflows/README.md", "go vet ./...\n")
			publishCI(t, dir, "jobs: {}\n")
			got, _ := wholeTreeFlags(dir)
			if fmt.Sprint(got) != tc.want {
				t.Fatalf("flags %v, want %s", got, tc.want)
			}
		})
	}
}

// A vet of a module of its own says nothing about its parent, unless the tree
// being vetted no longer has it as one.
func TestWholeTreeFlagsStopAtAModule(t *testing.T) {
	const sub = "jobs:\n  v:\n    steps:\n      - working-directory: a/b\n        run: "
	for name, ci := range map[string]string{
		"plain vet": sub + "go vet ./...\n",
		"doubt":     sub + "go vet ./s\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := newClone(t, false)
			write(t, dir, ".github/workflows/root.yml", step("go vet -unsafeptr=false ./..."))
			write(t, dir, "a/b/go.mod", "module example.test/b\n\ngo 1.27\n")
			publishCI(t, dir, ci)
			if got, _ := wholeTreeFlags(dir); fmt.Sprint(got) != "map[.:[-unsafeptr=false]]" {
				t.Fatalf("flags %v beside a nested module", got)
			}
			if err := os.Remove(filepath.Join(dir, "a", "b", "go.mod")); err != nil {
				t.Fatal(err)
			}
			if got, _ := wholeTreeFlags(dir); len(got) != 0 {
				t.Fatalf("flags %v once the module is folded into the root", got)
			}
		})
	}
	// A module only the pushed tree has does not shelter the root from the CI's
	// vet of that directory.
	t.Run("only pushed", func(t *testing.T) {
		dir := newClone(t, false)
		write(t, dir, ".github/workflows/root.yml", step("go vet -unsafeptr=false ./..."))
		publishCI(t, dir, sub+"go vet ./...\n")
		write(t, dir, "a/b/go.mod", "module example.test/b\n\ngo 1.27\n")
		if got, _ := wholeTreeFlags(dir); len(got) != 0 {
			t.Fatalf("flags %v", got)
		}
	})
}

func TestWholeTreeFlagsNeedAReadableDefaultBranch(t *testing.T) {
	if got, ref := wholeTreeFlags(t.TempDir()); got != nil || ref != "" {
		t.Fatalf("%v from %q with no default branch", got, ref)
	}
	for name, object := range map[string]string{
		"the root tree":      "origin/main^{tree}",
		"the workflows tree": "origin/main:.github/workflows",
		"the workflow":       "origin/main:.github/workflows/ci.yml",
	} {
		t.Run(name, func(t *testing.T) {
			dir := newClone(t, false)
			publishCI(t, dir, step("go vet -unsafeptr=false ./..."))
			oid := git(t, dir, "rev-parse", object)
			if err := os.Remove(filepath.Join(dir, ".git", "objects", oid[:2], oid[2:])); err != nil {
				t.Fatal(err)
			}
			if got, _ := wholeTreeFlags(dir); got != nil {
				t.Fatalf("flags %v with %s missing", got, name)
			}
		})
	}
	t.Run("go.work", func(t *testing.T) {
		dir := newClone(t, false)
		commit(t, dir, "go.work", "go 1.27\n\nuse .\n")
		publishCI(t, dir, step("go vet -unsafeptr=false ./..."))
		if got, _ := wholeTreeFlags(dir); got != nil {
			t.Fatalf("flags %v beside a go.work", got)
		}
	})
}
