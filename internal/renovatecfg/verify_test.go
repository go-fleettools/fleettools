package renovatecfg

import (
	"strings"
	"testing"
)

func TestEditRefusesWhenItsProofFails(t *testing.T) {
	old := verifyOutput
	defer func() { verifyOutput = old }()
	verifyOutput = func(in, out string, removed []string) error { return errTest }
	out, removed, err := Edit(`{"extends":["github>acme/.github"]}`, acme)
	if err == nil || !strings.Contains(err.Error(), "refusing to rewrite") {
		t.Fatalf("err = %v, want a refusal", err)
	}
	if out != "" || removed != nil {
		t.Fatalf("a refused edit returned %q %v", out, removed)
	}
}

type testErr struct{}

func (testErr) Error() string { return "proof failed" }

var errTest = testErr{}

func TestVerifyNamesWhichSideIsNotJSON(t *testing.T) {
	if err := verify(`{`, `{}`, nil); err == nil || !strings.Contains(err.Error(), "unexpected end of JSON input") || strings.Contains(err.Error(), "the result is not JSON") {
		t.Fatalf("invalid input: err = %v, want the parse error of the input alone", err)
	}
	if err := verify(`{}`, `{`, nil); err == nil || !strings.Contains(err.Error(), "the result is not JSON") {
		t.Fatalf("invalid output: err = %v, want \"the result is not JSON\"", err)
	}
	if err := verify(`{"extends":["a"]}`, `{}`, []string{"a"}); err != nil {
		t.Fatalf("a correct edit refused: %v", err)
	}
}
