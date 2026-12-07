package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// repoServer is a GitHub stand-in that serves a REPOSITORY at /repos/o/r and
// deletes it on DELETE, the way the real API does for a token with delete_repo.
type revRepoServer struct {
	repoDeletes int
	gone        bool
}

func (s *revRepoServer) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r" {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		switch r.Method {
		case http.MethodGet:
			if s.gone {
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{
				"id": 7, "full_name": "o/r", "html_url": "https://example.invalid/o/r",
			})
		case http.MethodDelete:
			s.repoDeletes++
			s.gone = true
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestReviewDeleteCommentRepoQueryInjection: a repository name carrying '?'
// (or '#') truncates the URL path built by commentURL, so the "comment" GET,
// DELETE and 404 proof all address /repos/o/r — the REPOSITORY. The pre-read
// accepts the repo JSON because it only checks id != 0, never id == --comment.
func TestReviewDeleteCommentRepoQueryInjection(t *testing.T) {
	for _, repo := range []string{"o/r?x=", "o/r#"} {
		t.Run(repo, func(t *testing.T) {
			s := &revRepoServer{}
			out, err := runGhissue(t, repo, "--delete", "--comment", "42",
				"--base", s.start(t), "--token-file", tokenFile(t, "k"),
				"--confirm", repo+"#comment-42")
			if s.repoDeletes != 0 {
				t.Fatalf("a DELETE reached /repos/o/r (the repository) via --delete --comment; err=%v\n%s", err, out)
			}
			if err == nil {
				t.Fatalf("repository %q accepted:\n%s", repo, out)
			}
		})
	}
}

// TestReviewDeleteCommentIDMismatch: the pre-read must be the comment named by
// --comment; a reply carrying another id must stop the act before any DELETE.
func TestReviewDeleteCommentIDMismatch(t *testing.T) {
	deletes := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deletes++
			w.WriteHeader(http.StatusNoContent)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"id": 99, "body": "other"})
	}))
	t.Cleanup(srv.Close)
	out, err := runGhissue(t, "o/r", "--delete", "--comment", "42",
		"--base", srv.URL, "--token-file", tokenFile(t, "k"), "--confirm", "o/r#comment-42")
	if deletes != 0 || err == nil {
		t.Fatalf("pre-read answered id 99 for --comment 42, yet deletes=%d err=%v\n%s", deletes, err, out)
	}
}
