package main

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

// A loader failure on an empty module cache: the reason comes after the download
// progress, and must survive both the stderr cut and the one-line cut.
func TestReasonSurvivesDownloadProgress(t *testing.T) {
	const reason = "go: updates to go.mod needed; to update it:"
	stderr := "govulncheck: loading packages: \n" +
		"err: exit status 1: stderr: go: downloading example.com/first v1.0.0\n" +
		reason + "\n\tgo mod tidy\n" +
		strings.Repeat("go: downloading example.com/some/long/module/path v0.0.1\n", 20)

	s := judge(nil, []byte(stderr), errors.New("exit status 1"), "")
	if strings.Contains(s.Err, "go: downloading") {
		t.Errorf("download progress kept: %s", s.Err)
	}
	r := result{Repo: "acme/a", Status: Unread, Err: "1 of 4 module scans UNREAD: fat32demo (linux): " + s.Err}
	got := line(r)
	for _, want := range []string{"fat32demo (linux)", reason, "go mod tidy"} {
		if !strings.Contains(got, want) {
			t.Errorf("line lacks %q: %s", want, got)
		}
	}
}

func TestLongReasonKeepsBothEnds(t *testing.T) {
	short := strings.Repeat("a", 600)
	if got := firstLine(short); got != short {
		t.Errorf("a reason of 600 bytes was cut to %d", len(got))
	}
	long := "module-named-first " + strings.Repeat("é", 1000) + " the-cause-last"
	got := firstLine(long)
	if len(got) > 600 || !utf8.ValidString(got) {
		t.Errorf("%d bytes, valid=%v", len(got), utf8.ValidString(got))
	}
	if !strings.HasPrefix(got, "module-named-first ") || !strings.HasSuffix(got, " the-cause-last") {
		t.Errorf("an end is missing: %s", got)
	}
}
