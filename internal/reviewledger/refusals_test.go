// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package reviewledger

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestReadHookBounds(t *testing.T) {
	if _, _, err := ReadHook(iotest.ErrReader(errors.New("boom"))); err == nil {
		t.Fatal("a read error was swallowed")
	}
	_, raw, err := ReadHook(strings.NewReader(strings.Repeat("x", MaxHook+1)))
	if err == nil || len(raw) != MaxHook {
		t.Fatalf("over the bound: err=%v len=%d", err, len(raw))
	}
	pre, post := `{"agent_id":"`, `"}`
	exact := pre + strings.Repeat("a", MaxHook-len(pre)-len(post)) + post
	in, raw, err := ReadHook(strings.NewReader(exact))
	if err != nil || len(raw) != MaxHook || in.AgentID == "" {
		t.Fatalf("exactly at the bound must be read: %v", err)
	}
}

func TestStdout(t *testing.T) {
	for _, c := range []struct{ name, resp, want string }{
		{"object", `{"stdout":"out","stderr":"e"}`, "out"},
		{"bare string", `"bare"`, "bare"},
		{"empty stdout", `{"stdout":""}`, ""},
		{"no stdout", `{"stderr":"e"}`, ""},
		{"number", `5`, ""},
		{"absent", ``, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := HookInput{ToolResponse: json.RawMessage(c.resp)}
			if got := h.Stdout(); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestConfigDirUnknown(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	if _, err := CaptureDir(); err == nil {
		t.Fatal("CaptureDir without a config dir must fail")
	}
	if _, err := LedgerPath(); err == nil {
		t.Fatal("LedgerPath without a config dir must fail")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	for _, f := range []func() (string, error){CaptureDir, LedgerPath} {
		p, err := f()
		if err != nil || !strings.HasPrefix(p, home) || !strings.Contains(p, "reviewledger") {
			t.Fatalf("path %q err %v", p, err)
		}
	}
}

func notRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("permission bits do not bind root")
	}
}

func TestCaptureRefusals(t *testing.T) {
	raw := []byte(`{}`)
	t.Run("parent is a file", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Capture(filepath.Join(f, "sub"), raw, time.Unix(1, 0)); err == nil {
			t.Fatal("mkdir under a file accepted")
		}
	})
	t.Run("unreadable directory", func(t *testing.T) {
		notRoot(t)
		d := filepath.Join(t.TempDir(), "cap")
		if err := os.Mkdir(d, 0o300); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(d, 0o700) })
		if _, err := Capture(d, raw, time.Unix(1, 0)); err == nil {
			t.Fatal("a directory that cannot be listed was written to")
		}
	})
	t.Run("same instant twice", func(t *testing.T) {
		d := filepath.Join(t.TempDir(), "cap")
		if _, err := Capture(d, raw, time.Unix(5, 0)); err != nil {
			t.Fatal(err)
		}
		if _, err := Capture(d, raw, time.Unix(5, 0)); err == nil {
			t.Fatal("an existing capture was overwritten")
		}
	})
	t.Run("bound", func(t *testing.T) {
		d := filepath.Join(t.TempDir(), "cap")
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
		for i := range maxCaptures - 1 {
			if err := os.WriteFile(filepath.Join(d, fmt.Sprintf("f%d", i)), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := Capture(d, raw, time.Unix(9, 0)); err != nil {
			t.Fatalf("one below the bound refused: %v", err)
		}
		if _, err := Capture(d, raw, time.Unix(10, 0)); err == nil {
			t.Fatal("at the bound, a file was still written")
		}
	})
}

func TestFieldsRefusesNonObject(t *testing.T) {
	if _, err := Fields([]byte(`not json`)); err == nil {
		t.Fatal("garbage accepted")
	}
	if _, err := Fields([]byte(`[1]`)); err == nil {
		t.Fatal("a non-object accepted")
	}
}

func TestLedgerRefusals(t *testing.T) {
	t.Run("append: parent is a file", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "file")
		os.WriteFile(f, nil, 0o600)
		if err := (Ledger{Path: filepath.Join(f, "l.jsonl")}).Append(rec(nil)); err == nil {
			t.Fatal("accepted")
		}
	})
	t.Run("append: path is a directory", func(t *testing.T) {
		if err := (Ledger{Path: t.TempDir()}).Append(rec(nil)); err == nil {
			t.Fatal("accepted")
		}
	})
	t.Run("append: line over the bound", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "l.jsonl")
		big := rec(func(r *Record) { r.SessionID = strings.Repeat("a", MaxLine) })
		if err := (Ledger{Path: p}).Append(big); err == nil {
			t.Fatal("accepted")
		}
		if _, err := os.Stat(p); err == nil {
			t.Fatal("the file was created for a refused record")
		}
	})
	t.Run("read: path under a file", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "file")
		os.WriteFile(f, nil, 0o600)
		if _, _, err := (Ledger{Path: filepath.Join(f, "l.jsonl")}).Read(); err == nil {
			t.Fatal("an unreadable ledger read as empty")
		}
	})
	t.Run("read: a directory", func(t *testing.T) {
		if _, _, err := (Ledger{Path: t.TempDir()}).Read(); err == nil {
			t.Fatal("a directory read as a ledger")
		}
	})
	t.Run("read: counts bad lines, keeps good ones", func(t *testing.T) {
		good, _ := rec(nil).Line()
		over := append(append([]byte{}, good...), bytes.Repeat([]byte(" "), MaxLine)...)
		p := filepath.Join(t.TempDir(), "l.jsonl")
		data := bytes.Join([][]byte{good, []byte("junk"), over, {}, good}, []byte("\n"))
		os.WriteFile(p, data, 0o600)
		recs, bad, err := (Ledger{Path: p}).Read()
		if err != nil || len(recs) != 2 || bad != 2 {
			t.Fatalf("recs=%d bad=%d err=%v", len(recs), bad, err)
		}
	})
}

func TestVerifyAnyPassingRecordWins(t *testing.T) {
	good := rec(nil)
	bad := rec(func(r *Record) { r.AgentID = "caller" })
	if err := Verify(key, []Record{good, bad}, url, facts(nil), Caller{AgentID: "caller"}); err != nil {
		t.Fatalf("a passing record followed by a failing one: %v", err)
	}
}

func TestValidateBounds(t *testing.T) {
	for _, c := range []struct {
		name string
		mod  func(*Record)
		ok   bool
	}{
		{"id at the bound", func(r *Record) { r.AgentID = strings.Repeat("a", maxIDLen) }, true},
		{"id over the bound", func(r *Record) { r.AgentID = strings.Repeat("a", maxIDLen+1) }, false},
		{"space in id", func(r *Record) { r.AgentID = "a b" }, false},
		{"del in id", func(r *Record) { r.AgentID = "a\x7f" }, false},
		{"time not RFC 3339", func(r *Record) { r.Time = "yesterday" }, false},
		{"short head", func(r *Record) { r.Heads = []string{"abc"} }, false},
		{"no head", func(r *Record) { r.Heads = nil }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rec(c.mod)
			if err := r.Validate(); (err == nil) != c.ok {
				t.Fatalf("Validate = %v, want ok=%v", err, c.ok)
			}
		})
	}
	good, _ := rec(nil).Line()
	over := append(append([]byte{}, good...), bytes.Repeat([]byte(" "), MaxLine)...)
	if _, err := ParseRecord(over); err == nil {
		t.Fatal("a valid record padded past the line bound was accepted")
	}
	if _, err := ParseRecord(good); err != nil {
		t.Fatal(err)
	}
}

func TestKeychainRefusals(t *testing.T) {
	t.Run("find fails to run", func(t *testing.T) {
		k := Keychain{Exe: "/bin/h", Run: func(string, ...string) (string, int, error) { return "", 0, errors.New("no security") }}
		if _, err := k.Key(true); err == nil {
			t.Fatal("accepted")
		}
	})
	t.Run("find exits with another status", func(t *testing.T) {
		k := Keychain{Exe: "/bin/h", Run: func(string, ...string) (string, int, error) { return "", 1, nil }}
		if _, err := k.Key(true); err == nil || !strings.Contains(err.Error(), "exited 1") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("Exe with a character that breaks the command", func(t *testing.T) {
		for _, exe := range []string{"", "/a b", "/a\tb", "/a\nb", `/a"b`, "/a'b", `/a\b`} {
			adds := 0
			k := Keychain{Exe: exe, Run: func(_ string, args ...string) (string, int, error) {
				if args[0] == "-i" {
					adds++
				}
				return "", notFound, nil
			}}
			if _, err := k.Key(true); err == nil || adds != 0 {
				t.Fatalf("Exe %q: err=%v adds=%d", exe, err, adds)
			}
		}
	})
	t.Run("add fails", func(t *testing.T) {
		for name, run := range map[string]func(string, ...string) (string, int, error){
			"status": func(_ string, a ...string) (string, int, error) {
				if a[0] == "-i" {
					return "", 2, nil
				}
				return "", notFound, nil
			},
			"error": func(_ string, a ...string) (string, int, error) {
				if a[0] == "-i" {
					return "", 0, errors.New("x")
				}
				return "", notFound, nil
			},
		} {
			if _, err := (Keychain{Exe: "/bin/h", Run: run}).Key(true); err == nil {
				t.Fatalf("%s: accepted", name)
			}
		}
	})
	t.Run("stored key is malformed", func(t *testing.T) {
		for _, out := range []string{"zz\n", strings.Repeat("ab", 31), strings.Repeat("ab", 33), ""} {
			k := Keychain{Run: func(string, ...string) (string, int, error) { return out, 0, nil }}
			if _, err := k.Key(false); err == nil {
				t.Fatalf("%q accepted", out)
			}
		}
	})
}

func TestKeychainRealProgram(t *testing.T) {
	for _, bin := range []string{"/usr/bin/false", "/bin/false"} {
		if _, err := os.Stat(bin); err != nil {
			continue
		}
		old := securityBin
		securityBin = bin
		t.Cleanup(func() { securityBin = old })
		_, err := Keychain{Exe: "/bin/h"}.Key(true)
		if err == nil || !strings.Contains(err.Error(), "exited 1") {
			t.Fatalf("a program that exits 1: %v", err)
		}
		securityBin = filepath.Join(t.TempDir(), "absent")
		if _, err := (Keychain{Exe: "/bin/h"}).Key(true); err == nil || strings.Contains(err.Error(), "exited") {
			t.Fatalf("a program that cannot start: %v", err)
		}
		return
	}
	t.Skip("no false(1) to stand in for security(1)")
}
