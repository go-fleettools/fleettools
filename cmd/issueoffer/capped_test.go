// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"errors"
	"io"
	"os"
	"testing"
)

// maxReads is far above what any transcript here needs (a window grows by 4x).
const maxReads = 40

var errTooManyReads = errors.New("too many reads: the window loop does not end")

// cappedReader fails after maxReads reads, so a replyOf that never returns is
// a test failure and not a hang.
type cappedReader struct {
	r io.ReaderAt
	n int
}

func (c *cappedReader) ReadAt(p []byte, off int64) (int, error) {
	if c.n++; c.n > maxReads {
		return 0, errTooManyReads
	}
	return c.r.ReadAt(p, off)
}

var defaultReaderAt = readerAt

func TestDefaultReaderAtIsTheFile(t *testing.T) {
	f, err := os.Open(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got := defaultReaderAt(f); got != io.ReaderAt(f) {
		t.Errorf("the default wraps the file: %T", got)
	}
}

func TestMain(m *testing.M) {
	readerAt = func(f *os.File) io.ReaderAt { return &cappedReader{r: f} }
	os.Exit(m.Run())
}

func TestCappedReaderStopsALoop(t *testing.T) {
	c := &cappedReader{r: &cappedReader{r: zeros{}}}
	var err error
	for range maxReads + 1 {
		_, err = c.ReadAt(make([]byte, 1), 0)
	}
	if !errors.Is(err, errTooManyReads) {
		t.Errorf("read %d did not fail: %v", maxReads+1, err)
	}
}

type zeros struct{}

func (zeros) ReadAt(p []byte, _ int64) (int, error) { return len(p), nil }
