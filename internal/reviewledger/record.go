// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

// Package reviewledger records WHICH AGENT POSTED a review comment, from the
// harness hook input instead of from GitHub. It records the POSTER, not the
// reviewer.
//
// Every agent on this machine posts as the same GitHub user, so a review
// comment says nothing about whether the reviewer was a different agent from
// the one merging. The harness knows: every hook input carries agent_id and
// agent_type for a subagent's tool call (hooks reference, 2026-12-12). A
// PostToolUse hook records, for each ghissue comment that holds a Verdict line,
// who posted it; a PreToolUse gate checks that record before ghmerge/ghrelease
// accept --review.
//
// ⛔ THE SIGNATURE IS A SEAL, NOT A BOUNDARY. A record is MACed with a key held
// in the macOS Keychain, so editing the JSONL by hand is detected. But an agent
// that can run the hook binary with a forged stdin, or run `security
// find-generic-password`, can mint a record. The boundary is therefore the
// guard-bash refusal of both (filed as a gitsafe issue), and the forgeability
// test of the harness fields (cmd/reviewledger --capture), not the MAC alone.
//
// A record binds repo, pull request number and head SHA; the gate compares them
// with the pull request the command merges (MergeTarget), hashes the comment
// body as GitHub stores it, has no exception for another GitHub login, and
// refuses whatever it cannot read.
//
// KNOWN LIMITS (documented, not coded): the threat model is an honest agent on
// the documented shortest path. The command is judged from a real shell syntax
// tree (mvdan.cc/sh, see shell.go) and the DEFAULT IS REFUSAL: a command that
// names a gated tool (case folded, quotes removed) is read only when every word
// naming it is a plain direct invocation (alone, behind a listed wrapper, or as
// the text of sh -c / eval at the head of a call). Any other word naming it (a
// heredoc, here-string, pipe into a shell, find -exec, trap, alias, function
// argument, zsh =cmd or noglob, a wrapper before a shell) is refused, not
// modelled; so is a word the shell would compute (parameter, substitution, glob,
// $'...'), a command that does not parse, and one over the size or nesting
// bound. Dynamic execution (a shell fed from stdin or a file the same command
// wrote, source of a non-literal, xargs/find -exec, computed eval) and the run
// of a path the same command created are refused outright, and so is review
// evidence (--review or a review-comment URL) outside a plain gated call or an
// allowlisted data program (evidence.go, dynexec.go). Not covered: evidence
// assembled at run time, or a file written by an earlier call; only a ledger
// check inside ghmerge closes those. A payload whose event is not a known lifecycle event, or which has a
// tool or a command, is judged, so renamed fields are refused. Not covered: a record minted from text that was only echoed, and
// deliberate forgery. Also not covered: the record names who POSTED, not who reviewed, so
// a reviewer-typed subagent that only relays a file written by the implementer
// yields a passing record.
//
// STATUS, stated plainly: agent_id and agent_type are taken from the harness
// hook input, and STEP 0 (cmd/reviewledger --capture of real hook input, to
// test that an agent cannot set them) has NOT been run. The guard-bash refusal
// named above is NOT merged. Until both are in place the record ATTESTS the
// poster; it proves nothing.
package reviewledger

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Version is the record format; a record of another version is refused.
const Version = 1

// Bounds: a ledger line is data from a file an agent can reach, so it is
// bounded before it is parsed.
const (
	MaxLine  = 16 << 10
	maxHeads = 16
	maxIDLen = 128
)

// Record is one posted review, as the hook saw it.
type Record struct {
	V          int      `json:"v"`
	URL        string   `json:"url"`
	Repo       string   `json:"repo"`
	Number     int      `json:"number"`
	Heads      []string `json:"heads"`
	SessionID  string   `json:"session_id"`
	AgentID    string   `json:"agent_id"`
	AgentType  string   `json:"agent_type"`
	Time       string   `json:"time"`
	BodySHA256 string   `json:"body_sha256"`
	MAC        string   `json:"mac"`
}

var (
	commentURL = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/(?:pull|issues)/([0-9]{1,9})#issuecomment-([0-9]{1,18})$`)
	hex40      = regexp.MustCompile(`^[0-9a-f]{40}$`)
	hex64      = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ParseCommentURL splits a comment URL into repository, PR number and comment
// id. ok is false for anything else.
func ParseCommentURL(u string) (repo string, number int, id string, ok bool) {
	m := commentURL.FindStringSubmatch(u)
	if m == nil {
		return "", 0, "", false
	}
	n := 0
	fmt.Sscanf(m[2], "%d", &n)
	return m[1], n, m[3], n > 0
}

// BodyHash is the digest of the comment body's RAW bytes, never of a parsed
// or trimmed form.
func BodyHash(body []byte) string {
	s := sha256.Sum256(body)
	return hex.EncodeToString(s[:])
}

func printableID(s string) bool {
	if len(s) > maxIDLen {
		return false
	}
	for _, r := range s {
		if r < 0x21 || r > 0x7e {
			return false
		}
	}
	return true
}

// Validate refuses a record that is not well formed. It does not check the MAC.
func (r Record) Validate() error {
	repo, n, _, ok := ParseCommentURL(r.URL)
	switch {
	case r.V != Version:
		return fmt.Errorf("record version %d, want %d", r.V, Version)
	case !ok:
		return errors.New("url is not a GitHub comment URL")
	case repo != r.Repo || n != r.Number:
		return errors.New("url does not match repo/number")
	case len(r.Heads) == 0 || len(r.Heads) > maxHeads:
		return errors.New("heads: wrong count")
	case !hex64.MatchString(r.BodySHA256):
		return errors.New("body_sha256 is not a sha256")
	case !hex64.MatchString(r.MAC):
		return errors.New("mac is not 64 hex digits")
	case !printableID(r.SessionID) || !printableID(r.AgentID) || !printableID(r.AgentType):
		return errors.New("identity field is not printable ASCII within bounds")
	}
	for _, h := range r.Heads {
		if !hex40.MatchString(h) {
			return errors.New("heads: not a full 40-hex SHA")
		}
	}
	if _, err := time.Parse(time.RFC3339, r.Time); err != nil {
		return errors.New("time is not RFC 3339")
	}
	return nil
}

// ParseRecord reads one ledger line, bounded, strict (unknown fields refused),
// and validated.
func ParseRecord(line []byte) (Record, error) {
	var r Record
	if len(line) > MaxLine {
		return r, errors.New("line over the bound")
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return Record{}, err
	}
	if dec.More() {
		return Record{}, errors.New("trailing data")
	}
	if err := r.Validate(); err != nil {
		return Record{}, err
	}
	return r, nil
}

// Line is the record's JSONL form (no newline).
func (r Record) Line() ([]byte, error) { return json.Marshal(r) }

func (r Record) canonical() []byte {
	r.MAC = ""
	b, _ := json.Marshal(r)
	return append([]byte("reviewledger/v1\n"), b...)
}

// Sign sets r.MAC (HMAC-SHA256 over the canonical form).
func Sign(key []byte, r Record) Record {
	m := hmac.New(sha256.New, key)
	m.Write(r.canonical())
	r.MAC = hex.EncodeToString(m.Sum(nil))
	return r
}

// MACValid reports whether r.MAC is the MAC of the rest, in constant time.
func MACValid(key []byte, r Record) bool {
	want, err := hex.DecodeString(Sign(key, r).MAC)
	got, err2 := hex.DecodeString(r.MAC)
	return err == nil && err2 == nil && len(key) > 0 && hmac.Equal(want, got)
}

// HasVerdictLine reports whether some line of body starts, after spaces and
// markdown emphasis or quote marks, with "Verdict:".
//
// ⛔ It is deliberately the MINIMUM. Verdict parsing in renovatededup's fold.go
// took eight defect rounds; this check only decides whether a comment is worth
// recording. A false negative leaves no record, and a merge then fails closed;
// a false positive records one comment too many, which is harmless. Meaning
// of the verdict is ghmerge's business, not the ledger's.
func HasVerdictLine(body []byte) bool {
	for _, l := range strings.Split(string(body), "\n") {
		l = strings.TrimLeft(l, " \t*_>#")
		if strings.HasPrefix(l, "Verdict:") {
			return true
		}
	}
	return false
}

var sha40 = regexp.MustCompile(`[0-9a-f]{40}`)

// HeadSHAs lists the distinct 40-hex lowercase tokens a body names, bounded.
// A token inside a longer hex run (a sha256) is skipped.
func HeadSHAs(body []byte) []string {
	var out []string
	seen := map[string]bool{}
	s := string(body)
	for _, loc := range sha40.FindAllStringIndex(s, -1) {
		if loc[0] > 0 && isHex(s[loc[0]-1]) || loc[1] < len(s) && isHex(s[loc[1]]) {
			continue
		}
		h := s[loc[0]:loc[1]]
		if !seen[h] && len(out) < maxHeads {
			seen[h] = true
			out = append(out, h)
		}
	}
	return out
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}
