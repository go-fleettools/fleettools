// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package reviewledger

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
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
	case r.Repo != f.Repo || r.Number != f.Number:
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
	line, err := r.Line()
	if err != nil {
		return err
	}
	if len(line) > MaxLine {
		return errors.New("record over the line bound")
	}
	if err := os.MkdirAll(filepath.Dir(l.Path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(l.Path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Read returns every well-formed record, oldest first, and the count of lines
// it could not parse (reported, never counted as clean).
func (l Ledger) Read() (recs []Record, bad int, err error) {
	f, err := os.Open(l.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	br := bufio.NewReaderSize(io.LimitReader(f, maxLedger), 64<<10)
	for {
		line, tooLong, rerr := readLine(br)
		if len(line) > 0 || tooLong {
			if tooLong {
				bad++
			} else if r, perr := ParseRecord(line); perr != nil {
				bad++
			} else {
				recs = append(recs, r)
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				return recs, bad, nil
			}
			return recs, bad, rerr
		}
	}
}

// readLine reads up to MaxLine bytes of one line, discarding the rest.
func readLine(br *bufio.Reader) (line []byte, tooLong bool, err error) {
	for {
		part, isPrefix, e := br.ReadLine()
		if e != nil {
			return line, tooLong, e
		}
		if !tooLong && len(line)+len(part) <= MaxLine {
			line = append(line, part...)
		} else {
			tooLong = true
		}
		if !isPrefix {
			return line, tooLong, nil
		}
	}
}
