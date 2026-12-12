// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package reviewledger

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// MaxHook bounds a hook payload read from stdin.
const MaxHook = 4 << 20

// HookInput is the part of a hook payload this tool reads. AgentID/AgentType
// are present for a subagent's tool call; whether an agent can forge them is
// what `reviewledger --capture` exists to settle.
type HookInput struct {
	SessionID      string `json:"session_id"`
	TranscriptPath string `json:"transcript_path"`
	EventName      string `json:"hook_event_name"`
	ToolName       string `json:"tool_name"`
	AgentID        string `json:"agent_id"`
	AgentType      string `json:"agent_type"`
	ToolInput      struct {
		Command string `json:"command"`
	} `json:"tool_input"`
	ToolResponse json.RawMessage `json:"tool_response"`
}

// ReadHook reads and parses one payload, bounded. raw is returned even when
// parsing fails, so a capture holds what really arrived.
func ReadHook(r io.Reader) (in HookInput, raw []byte, err error) {
	raw, err = io.ReadAll(io.LimitReader(r, MaxHook+1))
	if err != nil {
		return in, raw, err
	}
	if len(raw) > MaxHook {
		return in, raw[:MaxHook], errors.New("hook payload over the bound")
	}
	return in, raw, json.Unmarshal(raw, &in)
}

// Stdout extracts the Bash tool's stdout from tool_response, which the doc
// gives as an object with stdout/stderr; a bare string is accepted too.
func (h HookInput) Stdout() string {
	var o struct {
		Stdout string `json:"stdout"`
	}
	if json.Unmarshal(h.ToolResponse, &o) == nil && o.Stdout != "" {
		return o.Stdout
	}
	var s string
	if json.Unmarshal(h.ToolResponse, &s) == nil {
		return s
	}
	return ""
}

var anyCommentURL = regexp.MustCompile(`https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/(?:pull|issues)/[0-9]{1,9}#issuecomment-[0-9]{1,18}`)

// CommentURLs lists the comment URLs in text, in order, distinct.
func CommentURLs(text string) []string {
	var out []string
	for _, u := range anyCommentURL.FindAllString(text, -1) {
		if len(out) == 0 || out[len(out)-1] != u {
			out = append(out, u)
		}
	}
	return out
}

func base(tok string) string { return tok[strings.LastIndexByte(tok, '/')+1:] }

func unquote(s string) string { return strings.Trim(s, `"'`) }

// split reports a flag value unless it opens a quote it does not close on the
// same token (a path with a space), which is never guessed.
func split(s string) (string, bool) {
	if s != "" && (s[0] == '"' || s[0] == '\'') && (len(s) < 2 || s[len(s)-1] != s[0]) {
		return "", false
	}
	return unquote(s), true
}

// flagValue finds `--name value` or `--name=value` in the tokens after the
// first one whose basename is one of tools. ok is false when no tool matches.
func flagValue(command, name string, tools ...string) (vals []string, ok bool) {
	toks := strings.Fields(command)
	for i, t := range toks {
		if !contains(tools, base(unquote(t))) {
			continue
		}
		ok = true
		for j := i + 1; j < len(toks); j++ {
			switch {
			case toks[j] == name && j+1 < len(toks):
				if v, good := split(toks[j+1]); good {
					vals = append(vals, v)
				}
			case strings.HasPrefix(toks[j], name+"="):
				if v, good := split(strings.TrimPrefix(toks[j], name+"=")); good {
					vals = append(vals, v)
				}
			}
		}
	}
	return vals, ok
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// GhissueBodyFile returns the --body-file of a command invoking ghissue.
func GhissueBodyFile(command string) (path string, ok bool) {
	vals, ok := flagValue(command, "--body-file", "ghissue")
	if !ok || len(vals) != 1 {
		return "", false
	}
	return vals[0], true
}

// ReviewURLs returns the --review values of a ghmerge/ghrelease command; gate
// is true when one of them is invoked at all.
func ReviewURLs(command string) (urls []string, gate bool) {
	return flagValue(command, "--review", "ghmerge", "ghrelease")
}

// CaptureDir is where raw hook payloads go: under the user config dir, never
// inside a repository.
func CaptureDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "fleettools", "reviewledger", "capture"), nil
}

// LedgerPath is the append-only JSONL.
func LedgerPath() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "fleettools", "reviewledger", "ledger.jsonl"), nil
}

// maxCaptures bounds the capture directory.
const maxCaptures = 500

// Capture writes the raw payload to dir (0700) as a 0600 file. It refuses a
// directory with .git in its path, and stops at maxCaptures files.
func Capture(dir string, raw []byte, now time.Time) (string, error) {
	for _, p := range strings.Split(filepath.ToSlash(dir), "/") {
		if p == ".git" {
			return "", errors.New("capture directory is inside a .git")
		}
	}
	mkerr := os.MkdirAll(dir, 0o700)
	ents, rderr := os.ReadDir(dir)
	if err := errors.Join(mkerr, rderr); err != nil {
		return "", err
	}
	if len(ents) >= maxCaptures {
		return "", fmt.Errorf("capture directory holds %d files: not writing more", len(ents))
	}
	name := filepath.Join(dir, fmt.Sprintf("%s-%d.json", now.UTC().Format("20060102T150405.000000000Z"), os.Getpid()))
	// A failed OpenFile leaves f nil, whose Write and Close report os.ErrInvalid.
	f, oerr := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	_, werr := f.Write(raw)
	return name, errors.Join(oerr, werr, f.Close())
}

// Fields reports which identity fields a captured payload carries, with their
// values, as a one-line summary per field. It is the judge of the forgeability
// test: what a subagent's call carries that the main session's does not.
func Fields(raw []byte) (map[string]string, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, k := range []string{"hook_event_name", "tool_name", "session_id", "agent_id", "agent_type", "transcript_path"} {
		if v, ok := m[k]; ok {
			var s string
			if json.Unmarshal(v, &s) != nil {
				s = string(v)
			}
			out[k] = s
		} else {
			out[k] = "<absent>"
		}
	}
	return out, nil
}
