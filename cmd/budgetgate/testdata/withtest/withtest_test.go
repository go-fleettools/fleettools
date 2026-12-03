package withtest

import (
	"strings"
	"testing"
)

func TestSmallInputRefusedByTheLimit(t *testing.T) {
	in := strings.Repeat("a", 4096)
	if Parse([]byte(in), &Limits{MaxBytes: 16}) {
		t.Fatal("limit not enforced: err")
	}
	err := error(nil)
	if err != nil {
		t.Fatal(err)
	}
}
