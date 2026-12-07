package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Security review of #557. Each test fails on the reviewed head.
//
// The one object --confirm authorises is comment 42 of the repository it
// names, i.e. the request path /repos/<o>/<r>/issues/comments/42. secServer
// answers ANY path the way GitHub answers an object that exists (a JSON object
// with a non-zero id, a 204 to DELETE, a 404 afterwards) and records every
// DELETE, so a test can say what was actually destroyed.
type secServer struct {
	id      int64 // id carried by the object every GET returns
	deleted []string
}

func (s *secServer) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			if len(s.deleted) > 0 {
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{
				"id": s.id, "full_name": "o/r", "body": "x", "html_url": "https://example.invalid/x",
			})
		case http.MethodDelete:
			s.deleted = append(s.deleted, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (s *secServer) requireOnlyTheConfirmedComment(t *testing.T, want, out string, err error) {
	t.Helper()
	for _, p := range s.deleted {
		if p != want {
			t.Errorf("DELETE %s was sent; the confirmation covers %s only (err=%v)\n%s", p, want, err, out)
		}
	}
}

// The repository argument is joined into the URL as typed. One that carries a
// query or a fragment cuts the comment path off the request.
func TestSecDeleteCommentRepositoryArgumentCannotTruncateThePath(t *testing.T) {
	for _, repo := range []string{"o/r?x=", "o/r#"} {
		t.Run(repo, func(t *testing.T) {
			s := &secServer{id: 990001}
			out, err := runGhissue(t, repo, "--delete", "--comment", "42",
				"--confirm", repo+"#comment-42",
				"--base", s.start(t), "--token-file", tokenFile(t, "k"))
			s.requireOnlyTheConfirmedComment(t, "/repos/o/r/issues/comments/42", out, err)
			if err == nil {
				t.Errorf("a repository argument that is not owner/repo was accepted:\n%s", out)
			}
		})
	}
}

// --base is checked for its HOST only. A base that carries a path and a query
// or fragment replaces the whole address, while --confirm still names o/r#42.
func TestSecDeleteCommentBaseCannotRetargetTheDelete(t *testing.T) {
	for _, tail := range []string{"/repos/x/y/issues/comments/7?", "/repos/x/y/issues/comments/7#", "/repos/x/y?"} {
		t.Run(tail, func(t *testing.T) {
			s := &secServer{id: 7}
			out, err := runGhissue(t, "o/r", "--delete", "--comment", "42",
				"--confirm", "o/r#comment-42",
				"--base", s.start(t)+tail, "--token-file", tokenFile(t, "k"))
			s.requireOnlyTheConfirmedComment(t, "/repos/o/r/issues/comments/42", out, err)
			if err == nil {
				t.Errorf("accepted:\n%s", out)
			}
		})
	}
	// The production host passes the same check with the same tail.
	if err := checkBase("https://api.github.com/repos/x/y/issues/comments/7?"); err == nil {
		t.Error("checkBase accepts a base carrying a query on api.github.com")
	}
}

// The object read before the DELETE is never compared with the id asked for.
func TestSecDeleteCommentRefusesAReplyAboutAnotherID(t *testing.T) {
	s := &secServer{id: 7}
	out, err := runGhissue(t, "o/r", "--delete", "--comment", "42",
		"--confirm", "o/r#comment-42",
		"--base", s.start(t), "--token-file", tokenFile(t, "k"))
	if err == nil || len(s.deleted) != 0 {
		t.Errorf("the reply carried id 7, 42 was asked for; err=%v deleted=%v\n%s", err, s.deleted, out)
	}
}
