package main

import (
	"bytes"
	"strings"
	"testing"
)

// padTo returns exactly n bytes of non-inittrace stderr lines (1 KiB each).
func padTo(n int) []byte {
	var b bytes.Buffer
	for b.Len() < n {
		rem := n - b.Len()
		w := min(rem, 1024)
		b.WriteString(strings.Repeat("a", w-1))
		b.WriteByte('\n')
	}
	return b.Bytes()
}

// The stderr bound is asserted by COUNT, so it holds under -race too (where
// the RLIMIT_AS bomb tests cannot run): the literal 4 MiB below is the
// contract, not the constant under test.
func TestR6StderrBoundIsFourMiBByCount(t *testing.T) {
	if maxStderr != 4<<20 {
		t.Fatalf("maxStderr = %d, the documented bound is %d", maxStderr, 4<<20)
	}
	head := []byte(fooLine + "\n")
	ok := append(append([]byte{}, head...), padTo(4<<20-len(head))...)
	if len(ok) != 4<<20 {
		t.Fatalf("test input is %d bytes", len(ok))
	}
	if in, err := parseStderr(bytes.NewReader(ok)); err != nil || len(in) != 1 {
		t.Fatalf("exactly 4 MiB must be read: %v %v", in, err)
	}
	over := append(append([]byte{}, ok...), '\n')
	if _, err := parseStderr(bytes.NewReader(over)); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatalf("4 MiB + 1 byte must be refused: %v", err)
	}
	// A far larger stream is refused after reading only the bound.
	r := &countReader{}
	if _, err := parseStderr(r); err == nil {
		t.Fatalf("an endless stream was accepted")
	}
	if r.n > 4<<20+1+64<<10 {
		t.Errorf("read %d bytes of an endless stream before refusing; the bound is %d", r.n, 4<<20)
	}
}

type countReader struct{ n int }

func (c *countReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'a'
		if i%512 == 511 {
			p[i] = '\n'
		}
	}
	c.n += len(p)
	return len(p), nil
}
