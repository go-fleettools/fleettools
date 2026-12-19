package main

import (
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// --max-bytes math.MaxInt64 used to wrap max+1 negative: the reader read
// nothing, so an empty file was placed and the exit status was 0.
func TestDownloadMaxBytesBoundaries(t *testing.T) {
	const body = "0123456789" // 10 bytes
	api, _, _ := twoHosts(t, func(w http.ResponseWriter, q *http.Request) {
		// Flushed halfway: no Content-Length, so the cap is judged on the stream.
		fmt.Fprint(w, body[:5])
		w.(http.Flusher).Flush()
		fmt.Fprint(w, body[5:])
	})
	f := tokFile(t, 0o600)
	cases := []struct {
		max  int64
		code int
		file string // "" = no file
	}{
		{math.MaxInt64, 0, body},
		{math.MaxInt64 - 1, 0, body},
		{math.MaxInt64 - 1<<40, 0, body},
		{11, 0, body},
		{10, 0, body},    // exactly the cap
		{9, exitCap, ""}, // one byte over
		{1, exitCap, ""},
		{0, 2, ""},
		{-1, 2, ""},
		{math.MinInt64, 2, ""},
	}
	for _, c := range cases {
		t.Run(strconv.FormatInt(c.max, 10), func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "o")
			code, _, e := do(t, "--base", api, "--token-file", f, "--output", out, "--max-bytes", strconv.FormatInt(c.max, 10), "x")
			if code != c.code {
				t.Fatalf("code %d, want %d: %s", code, c.code, e)
			}
			b, err := os.ReadFile(out)
			if c.file == "" {
				if err == nil {
					t.Fatalf("file left behind: %q", b)
				}
				return
			}
			if string(b) != c.file {
				t.Fatalf("file holds %q, want %q", b, c.file)
			}
		})
	}
}

func TestDownloadStdoutMaxBytesBoundaries(t *testing.T) {
	api, _, _ := twoHosts(t, func(w http.ResponseWriter, q *http.Request) {
		fmt.Fprint(w, "01234")
		w.(http.Flusher).Flush()
		fmt.Fprint(w, "56789")
	})
	f := tokFile(t, 0o600)
	for _, max := range []int64{math.MaxInt64, math.MaxInt64 - 1, 10} {
		code, o, e := do(t, "--base", api, "--token-file", f, "--output", "-", "--max-bytes", strconv.FormatInt(max, 10), "x")
		if code != 0 || o != "0123456789" {
			t.Fatalf("max %d: code %d stdout %q: %s", max, code, o, e)
		}
	}
	if code, o, _ := do(t, "--base", api, "--token-file", f, "--output", "-", "--max-bytes", "9", "x"); code != exitCap || len(o) != 9 {
		t.Fatalf("one over: code %d, %d bytes", code, len(o))
	}
}

func TestOverReadLimit(t *testing.T) {
	for _, c := range [][2]int64{{math.MaxInt64, math.MaxInt64}, {math.MaxInt64 - 1, math.MaxInt64}, {10, 11}, {1, 2}} {
		if got := overReadLimit(c[0]); got != c[1] {
			t.Fatalf("overReadLimit(%d) = %d, want %d", c[0], got, c[1])
		}
	}
}
