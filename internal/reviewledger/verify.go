// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package reviewledger

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Facts are what the verifier re-reads from GitHub, never from the record.
type Facts struct {
	Repo        string
	Number      int
	PRHead      string // full 40-hex head SHA of the pull request NOW
	CommentBody []byte // raw bytes of the comment NOW
}

// Caller is the identity of whoever runs ghmerge/ghrelease, taken from the
// PreToolUse hook input (written by the harness), never from argv or env.
type Caller struct{ AgentID string }

// Reviewer types accepted as independent evidence.
var ReviewerTypes = []string{"reviewer", "security"}

// ErrNoRecord is returned when no signed record names the comment.
var ErrNoRecord = errors.New("no signed record for this comment")

// CheckOne judges one record against the facts. A nil result means the comment
// was posted by a different agent than the caller, of an accepted type, with
// its body and head SHA unchanged.
func CheckOne(key []byte, r Record, url string, f Facts, c Caller) error {
	switch {
	case r.URL != url:
		return errors.New("record is for another comment")
	case !MACValid(key, r):
		return errors.New("signature does not verify (record edited or foreign key)")
	case !strings.EqualFold(r.Repo, f.Repo) || r.Number != f.Number:
		return errors.New("record is for another pull request")
	case r.BodySHA256 != BodyHash(f.CommentBody):
		return errors.New("comment body changed since it was recorded: post a fresh review")
	case !hex40.MatchString(f.PRHead) || !slices.Contains(r.Heads, f.PRHead):
		return fmt.Errorf("review names %v, not the head %s", r.Heads, f.PRHead)
	case r.AgentID == "":
		return errors.New("posted from the main session, not by a subagent")
	case !slices.Contains(ReviewerTypes, r.AgentType):
		return fmt.Errorf("poster agent_type %q is not one of %v", r.AgentType, ReviewerTypes)
	case r.AgentID == c.AgentID:
		return errors.New("poster is the caller itself: NOT independent")
	}
	return nil
}

// Verify passes when ANY record for the URL passes, and otherwise returns the
// newest record's reason. Fail closed: no record is ErrNoRecord.
func Verify(key []byte, recs []Record, url string, f Facts, c Caller) error {
	var last error = ErrNoRecord
	for _, r := range recs {
		if r.URL != url {
			continue
		}
		err := CheckOne(key, r, url, f, c)
		if err == nil {
			return nil
		}
		last = err
	}
	return last
}

// Ledger is the append-only JSONL file.
type Ledger struct{ Path string }

// maxLedger bounds what a read takes in.
const maxLedger = 32 << 20

// Append adds one record: directory 0700, file 0600, one write.
func (l Ledger) Append(r Record) error {
	line, _ := r.Line() // a struct of strings and ints always marshals
	if len(line) > MaxLine {
		return errors.New("record over the line bound")
	}
	// A failed MkdirAll or OpenFile leaves f nil, whose Write, Chmod and Close
	// report os.ErrInvalid. One write, then the mode of a file that already
	// existed, then the close: every failure is joined, none is swallowed.
	mkerr := os.MkdirAll(filepath.Dir(l.Path), 0o700)
	f, oerr := os.OpenFile(l.Path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	_, werr := f.Write(append(line, '\n'))
	return errors.Join(mkerr, oerr, werr, f.Chmod(0o600), f.Close())
}

// Read returns every well-formed record, oldest first, and the count of lines
// it could not parse (reported, never counted as clean).
func (l Ledger) Read() (recs []Record, bad int, err error) {
	f, oerr := os.Open(l.Path)
	if errors.Is(oerr, os.ErrNotExist) {
		return nil, 0, nil
	}
	// A failed Open leaves f nil, whose Read and Close report os.ErrInvalid.
	raw, rerr := io.ReadAll(io.LimitReader(f, maxLedger+1))
	if err := errors.Join(oerr, rerr, f.Close()); err != nil {
		return nil, 0, err
	}
	if len(raw) > maxLedger {
		return nil, 0, fmt.Errorf("ledger over %d bytes: not read short (a record past the cut would read as absent); archive it", maxLedger)
	}
	for _, line := range bytes.Split(raw, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		r, perr := ParseRecord(line) // refuses a line over MaxLine itself
		if perr != nil {
			bad++
			continue
		}
		recs = append(recs, r)
	}
	return recs, bad, nil
}
