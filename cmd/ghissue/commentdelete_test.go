package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// cdServer models one comment: GET answers 200 until a DELETE, then answers
// afterGet. DELETE answers delStatus.
type cdServer struct {
	delStatus int // status of the DELETE; 0 means 204
	afterGet  int // status of a GET after the DELETE; 0 means 404
	deletes   int
	gets      int
	gone      bool
	token     string
}

func (s *cdServer) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && r.URL.Path != "/repos/o/r/issues/comments/42" {
			s.deletes++ // a DELETE of any other comment still counts
		}
		if r.URL.Path != "/repos/o/r/issues/comments/42" {
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusTeapot)
			return
		}
		s.token = r.Header.Get("Authorization")
		switch r.Method {
		case http.MethodGet:
			s.gets++
			if s.gone {
				st := s.afterGet
				if st == 0 {
					st = http.StatusNotFound
				}
				if st == http.StatusOK {
					json.NewEncoder(w).Encode(map[string]any{"id": 42, "body": "still here"})
					return
				}
				http.Error(w, `{"message":"Not Found"}`, st)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{
				"id": 42, "body": "internal design\nsecond line", "html_url": "https://example.invalid/c/42",
				"user": map[string]string{"login": "someone"},
			})
		case http.MethodDelete:
			s.deletes++
			st := s.delStatus
			if st == 0 {
				st = http.StatusNoContent
			}
			if st == http.StatusNoContent {
				s.gone = true
			}
			w.WriteHeader(st)
		default:
			http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func delComment(t *testing.T, base string, extra ...string) (string, error) {
	t.Helper()
	args := append([]string{"o/r", "--delete", "--comment", "42",
		"--base", base, "--token-file", tokenFile(t, "k")}, extra...)
	return runGhissue(t, args...)
}

func TestDeleteCommentHappyPath(t *testing.T) {
	s := &cdServer{}
	out, err := delComment(t, s.start(t), "--confirm", "o/r#comment-42")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if s.deletes != 1 || s.gets != 2 {
		t.Errorf("deletes=%d gets=%d, want 1 and 2 (read before, read after)", s.deletes, s.gets)
	}
	if s.token != "Bearer k" {
		t.Errorf("token header = %q, want it read from the token file", s.token)
	}
	for _, want := range []string{"by someone", "internal design", "confirmed", "404"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "second line") {
		t.Errorf("only the first line may be printed:\n%s", out)
	}
}

func TestDeleteCommentRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra []string
		want  string
	}{
		{"no --confirm", nil, "Retype the reference"},
		{"mismatched id", []string{"--confirm", "o/r#comment-43"}, "does not name the comment"},
		{"issue-style reference", []string{"--confirm", "o/r#42"}, "does not name the comment"},
		{"with --edit", []string{"--edit", "--confirm", "o/r#comment-42"}, "Give one"},
		{"with a body file", []string{"--body-file", "x", "--confirm", "o/r#comment-42"}, "nothing left"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &cdServer{}
			out, err := delComment(t, s.start(t), tc.extra...)
			if err == nil {
				t.Fatalf("accepted, want a refusal:\n%s", out)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not name %q", err, tc.want)
			}
			if s.deletes != 0 || s.gets != 0 {
				t.Errorf("a refusal reached the server: deletes=%d gets=%d", s.deletes, s.gets)
			}
		})
	}
}

func TestDeleteCommentRefusesAnIssueNumber(t *testing.T) {
	s := &cdServer{}
	_, err := runGhissue(t, "o/r", "7", "--delete", "--comment", "42", "--confirm", "o/r#comment-42",
		"--base", s.start(t), "--token-file", tokenFile(t, "k"))
	if err == nil || !strings.Contains(err.Error(), "no issue number") {
		t.Fatalf("err = %v", err)
	}
	if s.deletes != 0 {
		t.Error("DELETE sent")
	}
}

func TestDeleteCommentNon204IsAnError(t *testing.T) {
	s := &cdServer{delStatus: http.StatusForbidden}
	out, err := delComment(t, s.start(t), "--confirm", "o/r#comment-42")
	if err == nil {
		t.Fatalf("a 403 was accepted:\n%s", out)
	}
	if !strings.Contains(err.Error(), "403") {
		t.Errorf("error %q does not carry the status", err)
	}
	if s.gets != 1 {
		t.Errorf("gets=%d: no verification read may follow a failed DELETE", s.gets)
	}
}

func TestDeleteCommentStillReadableAfterwardsIsAnError(t *testing.T) {
	for _, st := range []int{http.StatusOK, http.StatusInternalServerError} {
		s := &cdServer{afterGet: st}
		out, err := delComment(t, s.start(t), "--confirm", "o/r#comment-42")
		if err == nil {
			t.Fatalf("status %d after the delete was accepted:\n%s", st, out)
		}
		if !strings.Contains(err.Error(), "not confirmed gone") {
			t.Errorf("error %q", err)
		}
		if strings.Contains(out, "deleted o/r") {
			t.Errorf("success printed despite status %d:\n%s", st, out)
		}
	}
}

func TestDeleteCommentDryRunSendsNoDelete(t *testing.T) {
	s := &cdServer{}
	out, err := delComment(t, s.start(t), "--confirm", "o/r#comment-42", "--dry-run")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if s.deletes != 0 || !strings.Contains(out, "nothing was sent") {
		t.Errorf("deletes=%d out=%s", s.deletes, out)
	}
}

// Each of these must refuse BEFORE a DELETE: a bad id, repository, base, token
// file or an unreadable comment may never reach the destructive request.
func TestDeleteCommentEarlyFailuresSendNoDelete(t *testing.T) {
	s := &cdServer{}
	base := s.start(t)
	tok := tokenFile(t, "k")
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"a negative id",
			[]string{"o/r", "--delete", "--comment", "-1", "--confirm", "o/r#comment--1", "--base", base, "--token-file", tok},
			"is not a comment id"},
		{"a malformed repository",
			[]string{"nonsense", "--delete", "--comment", "42", "--confirm", "x", "--base", base, "--token-file", tok},
			"nonsense"},
		{"a base outside the allow list",
			[]string{"o/r", "--delete", "--comment", "42", "--confirm", "o/r#comment-42", "--base", "https://evil.example", "--token-file", tok},
			"the token is never sent to it"},
		{"a missing token file",
			[]string{"o/r", "--delete", "--comment", "42", "--confirm", "o/r#comment-42", "--base", base, "--token-file", tok + ".absent"},
			"absent"},
		{"a comment that cannot be read",
			[]string{"o/r", "--delete", "--comment", "43", "--confirm", "o/r#comment-43", "--base", base, "--token-file", tok},
			"418"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runGhissue(t, tc.args...)
			if err == nil {
				t.Fatalf("accepted:\n%s", out)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not name %q", err, tc.want)
			}
			if s.deletes != 0 {
				t.Fatalf("a DELETE was sent")
			}
		})
	}
}
