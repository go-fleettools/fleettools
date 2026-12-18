package main

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// A body cut short exactly at --max-bytes (Content-Length says 300, the
// connection drops after 100) must not exit 0 on stdout: the file mode reports
// the same truncation as exit 2, because its copy reads max+1 bytes and sees
// the error, while copyCapped's 1-byte probe discards it.
func TestReview614TruncatedBodyAtCapIsNotSuccess(t *testing.T) {
	api, _, _ := twoHosts(t, func(w http.ResponseWriter, q *http.Request) {
		w.Header().Set("Content-Length", "300")
		io.WriteString(w, strings.Repeat("a", 100))
	})
	t.Chdir(t.TempDir())
	f := tokFile(t, 0o600)
	fcode, _, _ := do(t, "--base", api, "--token-file", f, "--output", "out", "--max-bytes", "100", "x")
	scode, o, e := do(t, "--base", api, "--token-file", f, "--output", "-", "--max-bytes", "100", "x")
	if fcode == 0 {
		t.Fatalf("control: file mode exited 0 on a truncated body")
	}
	if scode == 0 {
		t.Fatalf("stdout mode exited 0 on a truncated body (file mode: %d); stdout %d bytes, stderr %q", fcode, len(o), e)
	}
}

type errAfter struct{ r io.Reader }

func (e errAfter) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err == io.EOF {
		return n, errors.New("connection reset")
	}
	return n, err
}

// Unit form of the above: a read error right at the cap is swallowed.
func TestReview614CopyCappedSwallowsReadErrorAtCap(t *testing.T) {
	if _, err := copyCapped(io.Discard, errAfter{strings.NewReader(strings.Repeat("a", 10))}, 10); err == nil {
		t.Fatal("read error after exactly max bytes reported as success")
	}
}

// A read error from the network is labelled "writing stdout".
func TestReview614ReadErrorIsNotAWriteError(t *testing.T) {
	_, err := copyCapped(io.Discard, errAfter{strings.NewReader("abc")}, 10)
	if err == nil || strings.Contains(err.Error(), "writing stdout") {
		t.Fatalf("read error reported as %v", err)
	}
}
