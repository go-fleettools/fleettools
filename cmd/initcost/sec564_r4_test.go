package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// noisyScript is a stand-in binary whose init allocations are base + 0, 1, 2,
// 0, 1, 2... over its runs: the noise measured in crypto/tls and net/http.
func noisyScript(t *testing.T, base int) (bin, counter string) {
	t.Helper()
	counter = filepath.Join(t.TempDir(), "n")
	bin = script(t, `n=$(cat "`+counter+`" 2>/dev/null || echo 0)
echo $((n+1)) > "`+counter+`"
echo "init noisy @1 ms, 0.5 ms clock, 100 bytes, $(( `+strconv.Itoa(base)+` + n % 3 )) allocs" >&2`)
	return bin, counter
}

func r4check(args ...string) (string, error) {
	var out bytes.Buffer
	c := RootCmd()
	c.SetArgs(args)
	c.SetOut(&out)
	c.SetErr(&out)
	err := c.Execute()
	return out.String(), err
}

// Twenty checks of an unchanged noisy binary all pass; the same binary with 3
// more allocs (the noise is 2 wide) is refused every time; the baseline was
// written from at least writeRounds rounds.
func TestR4NoisyBinaryIsStableAndARiseIsRefused(t *testing.T) {
	bin, counter := noisyScript(t, 10)
	base := filepath.Join(t.TempDir(), "b.json")
	if out, err := r4check("check", "--baseline", base, "--write-baseline", "--rounds", "1", bin); err != nil {
		t.Fatalf("write: %v\n%s", err, out)
	}
	if b, _ := os.ReadFile(counter); strings.TrimSpace(string(b)) != strconv.Itoa(writeRounds) {
		t.Fatalf("--write-baseline ran %q rounds, want %d", b, writeRounds)
	}
	for i := 0; i < 20; i++ {
		if out, err := r4check("check", "--baseline", base, bin); err != nil {
			t.Fatalf("check %d of an unchanged binary refused: %v\n%s", i, err, out)
		}
	}
	worse, _ := noisyScript(t, 13)
	for i := 0; i < 5; i++ {
		out, err := r4check("check", "--baseline", base, worse)
		if err == nil || !strings.Contains(out, "minimum over 5 rounds") {
			t.Fatalf("check %d of a binary with +3 allocs: err=%v\n%s", i, err, out)
		}
	}
}

// A package absent from the baseline is refused on its minimum: allocs that
// appear in every round are new init work.
func TestR4NewPackageIsRefusedOnItsMinimum(t *testing.T) {
	bin, _ := noisyScript(t, 1)
	other := script(t, `echo "init other @1 ms, 0.5 ms clock, 1 bytes, 2 allocs" >&2`)
	base := filepath.Join(t.TempDir(), "b.json")
	if out, err := r4check("check", "--baseline", base, "--write-baseline", other); err != nil {
		t.Fatalf("write: %v\n%s", err, out)
	}
	out, err := r4check("check", "--baseline", base, bin)
	if err == nil || !strings.Contains(out, "noisy: new init work, at least 1 allocs") {
		t.Fatalf("err=%v\n%s", err, out)
	}
}

// A binary that exits 0 and leaves a child on stderr: the message does not say
// "cannot start", and names the child.
func TestR4ChildHoldingStderrIsNamed(t *testing.T) {
	bin := script(t, `echo "`+fooLine+`" >&2
sleep 30 &
exit 0`)
	_, err := once(context.Background(), bin, nil, 10*time.Second)
	if err == nil || !strings.Contains(err.Error(), "left a child process holding stderr open") {
		t.Fatalf("err=%v", err)
	}
}

// A bare name is refused, with the way to write a path.
func TestR4BareNameRefused(t *testing.T) {
	_, err := once(context.Background(), "nosuchbin", nil, time.Second)
	if err == nil || !strings.Contains(err.Error(), "./nosuchbin") {
		t.Fatalf("err=%v", err)
	}
}

// Only the top-level keys fold: import paths that differ in case are distinct,
// but an exact repeat inside "packages" is still refused.
func TestR4FoldOnlyTopLevelKeys(t *testing.T) {
	if err := noDuplicateKeys([]byte(`{"total_allocs":1,"packages":{"a/Foo":1,"a/foo":2}}`)); err != nil {
		t.Errorf("case-distinct packages refused: %v", err)
	}
	if err := noDuplicateKeys([]byte(`{"total_allocs":1,"packages":{"a/foo":1,"a/foo":2}}`)); err == nil {
		t.Error("exact duplicate package accepted")
	}
	if err := noDuplicateKeys([]byte(`{"total_allocs":1,"TOTAL_ALLOCS":2,"packages":{}}`)); err == nil {
		t.Error("folded top-level duplicate accepted")
	}
}

// goList passes --tags to go list: a flag-looking tag is refused, and a tag is
// forwarded (a package linked only under it is then seen).
func TestR4GoListTags(t *testing.T) {
	dir := t.TempDir()
	for n, c := range map[string]string{
		"go.mod":  "module r4tag\n\ngo 1.21\n",
		"main.go": "package main\n\nfunc main() {}\n",
		"tag.go":  "//go:build r4tag\n\npackage main\n\nimport _ \"regexp\"\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOWORK", "off")
	deps, err := goList(context.Background(), dir, ".", "r4tag")
	if err != nil || len(denyHits(deps, []string{"regexp"})) == 0 {
		t.Errorf("with the tag: deps=%v err=%v", deps, err)
	}
	deps, err = goList(context.Background(), dir, ".", "")
	if err != nil || len(denyHits(deps, []string{"regexp"})) != 0 {
		t.Errorf("empty tag: deps=%v err=%v", deps, err)
	}
	if _, err := goList(context.Background(), dir, ".", "-x"); err == nil {
		t.Error("a flag-looking tag was accepted")
	}
}

// --tags reaches go list through check.
func TestR4TagsFlagReachesGoList(t *testing.T) {
	dir := t.TempDir()
	for n, c := range map[string]string{
		"go.mod":  "module r4tag2\n\ngo 1.21\n",
		"main.go": "package main\n\nfunc main() {}\n",
		"tag.go":  "//go:build r4tag\n\npackage main\n\nimport _ \"regexp\"\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOWORK", "off")
	bin := script(t, `echo "`+fooLine+`" >&2`)
	base := filepath.Join(t.TempDir(), "b.json")
	if out, err := r4check("check", "--baseline", base, "--write-baseline", bin); err != nil {
		t.Fatalf("write: %v\n%s", err, out)
	}
	if out, err := r4check("check", "--baseline", base, "--dir", dir, "--pkg", ".", "--deny", "regexp", bin); err != nil {
		t.Errorf("without the tag: %v\n%s", err, out)
	}
	out, err := r4check("check", "--baseline", base, "--dir", dir, "--pkg", ".", "--deny", "regexp", "--tags", "r4tag", bin)
	if err == nil || !strings.Contains(out, "REFUSED") {
		t.Errorf("with --tags: err=%v\n%s", err, out)
	}
}
