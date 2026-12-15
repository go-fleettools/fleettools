package main

import (
	"bytes"
	"os"
	"testing"
)

// Security review r5 of #562 at 8821726. All names are synthetic.

// The gate is a substring search (T1); the fix replaces at sub-token boundaries.
// When the fix has nothing to replace, --fix answers "clean" and exits 0 without
// asking the gate.
func TestSecR5FixSaysCleanWhereTheGateRefuses(t *testing.T) {
	for _, body := range []string{
		"report by Aliciana\n",
		"host aliciasmbp.example.org\n",
		"signed aliciá\n",
	} {
		machine(t)
		p := write(t, "r.md", body)
		var out, errOut bytes.Buffer
		gate := run([]string{"--no-self", "--name", "alicia", p}, &out, &errOut)
		var fout, ferr bytes.Buffer
		fix := run([]string{"--no-self", "--name", "alicia", "--fix", p}, &fout, &ferr)
		got, _ := os.ReadFile(p)
		t.Logf("body=%q gate exit=%d; --fix exit=%d out=%q err=%q file=%q", body, gate, fix, fout.String(), ferr.String(), got)
		if gate == 1 && fix == 0 {
			t.Errorf("%q: the gate refuses (exit 1) and --fix answers exit 0: %q", body, fout.String())
		}
	}
}

// The same through export: must not certify.
func TestSecR5ExportOnAccountInsideAWord(t *testing.T) {
	code, got, msg := r3export(t, "report by Aliciana\n", "--name", "alicia")
	t.Logf("exit %d OUT=%q msg=%q", code, got, msg)
	if code == 0 {
		t.Errorf("export certified a text the gate refuses")
	}
}
