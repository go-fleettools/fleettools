package main

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/spf13/cobra"
)

// ⛔⛔ WHY THIS ACT EXISTS. `--edit --comment` cannot retract a comment: GitHub
// keeps every previous version under "edited", so a comment that published
// internal design stays readable. The only retraction is the REST DELETE of the
// comment (https://docs.github.com/en/rest/issues/comments#delete-an-issue-comment,
// DELETE /repos/{owner}/{repo}/issues/comments/{comment_id} → 204), which removes
// the comment and its edit history together.

// runDeleteComment deletes one issue comment, permanently.
//
// ⛔ Like --delete on an issue it demands --confirm retyped, here
// <owner/repo>#comment-<id>: no undo, and a boolean would not make the caller
// look at WHICH comment goes. It prints the author and first line first, sends the
// DELETE and requires the 204, then reads the id again and requires a 404: a 204
// says the request was accepted, only the 404 says the comment is gone.
func runDeleteComment(cmd *cobra.Command, args []string, o opts) error {
	out := cmd.OutOrStdout()
	if len(args) != 1 {
		return errors.New("--delete --comment addresses a comment by its own id: give <owner/repo> and --comment <id>, with no issue number")
	}
	if o.commentID <= 0 {
		return fmt.Errorf("--comment: %d is not a comment id", o.commentID)
	}
	if o.edit {
		return errors.New("--delete --comment destroys the comment; --edit would change it. Give one")
	}
	if o.doClose || o.doReopen || o.reason != "" || o.bodyFile != "" ||
		o.title != "" || len(o.addLabels)+len(o.removeLabels) > 0 {
		return errors.New("--delete --comment destroys the comment; there is nothing left to comment on, close, retitle or label")
	}
	owner, repo, err := splitRepo(args[0])
	if err != nil {
		return err
	}
	want := fmt.Sprintf("%s/%s#comment-%d", owner, repo, o.commentID)
	if o.confirm == "" {
		return fmt.Errorf("--delete --comment is permanent: the comment and its edit history go. Retype the reference to confirm: --confirm %s", want)
	}
	if strings.TrimSpace(o.confirm) != want {
		return fmt.Errorf("--confirm %q does not name the comment being deleted (%s)", o.confirm, want)
	}
	if err := checkBase(o.base); err != nil {
		return err
	}
	tok, err := readToken(o.tokFile)
	if err != nil {
		return err
	}
	c := newClient()

	cm, err := getComment(c, o.base, tok, owner, repo, o.commentID)
	if err != nil {
		return err
	}
	if cm.ID != o.commentID {
		return fmt.Errorf("refusing: the server returned comment %d, not %d; nothing was deleted", cm.ID, o.commentID)
	}
	fmt.Fprintf(out, "%s  %s  by %s\n  %s\n", want, cm.HTMLURL, cm.User.Login, firstLine(cm.Body))
	if o.dryRun {
		fmt.Fprintf(out, "dry run: would delete %s permanently; nothing was sent\n", want)
		return nil
	}
	url := commentURL(o.base, owner, repo, o.commentID)
	if _, err := do(c, http.MethodDelete, url, tok, nil, http.StatusNoContent); err != nil {
		return err
	}
	// ⛔ Read it again: anything but a 404 means the comment may still be public.
	if _, err := do(c, http.MethodGet, url, tok, nil, http.StatusNotFound); err != nil {
		return fmt.Errorf("DELETE returned 204 but the comment is not confirmed gone: %w", err)
	}
	fmt.Fprintf(out, "deleted %s permanently (confirmed: it now answers 404)\n", want)
	return nil
}
