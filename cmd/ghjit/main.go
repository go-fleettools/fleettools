// Command ghjit manages the single-use (just-in-time) self-hosted Actions
// runners of ONE repository: create, list, delete.
//
// It exists to run a job on a machine GitHub hosts no image for (an OpenBSD
// VM) without a registration token or a standing runner. ghrunnergroup manages
// organisation runner GROUPS and holds no credential to hand over; this command
// does, so it is its own program.
//
// The encoded_jit_config of a new runner is a credential. It is written to one
// file (created exclusively, 0600, outside any git work tree) and nowhere else:
// never stdout, stderr or an error message.
//
// References (read 2027-01-01):
//
//	https://docs.github.com/en/rest/actions/self-hosted-runners
//	  POST   /repos/{owner}/{repo}/actions/runners/generate-jitconfig  201, body name, runner_group_id, labels[1..100], work_folder; {runner, encoded_jit_config}; 404, 409, 422
//	  GET    /repos/{owner}/{repo}/actions/runners                     200, name, per_page<=100, page; {total_count, runners}
//	  GET    /repos/{owner}/{repo}/actions/runners/{runner_id}         200
//	  DELETE /repos/{owner}/{repo}/actions/runners/{runner_id}         204, 422
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/go-fleettools/fleettools/internal/apibase"
	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/fleet"
	"github.com/go-fleettools/fleettools/internal/ghclient"
	"github.com/go-fleettools/fleettools/internal/ghtoken"
	"github.com/go-fleettools/fleettools/internal/reponame"
	"github.com/spf13/cobra"
)

const (
	perPage   = 100
	maxLabels = 100
)

const longHelp = `Manages the single-use (just-in-time) self-hosted runners of one repository.

  ghjit create <owner/repo> --name N --runner-group-id ID --labels a,b --jitconfig-out FILE
               [--work-folder _work] [--allow-public] [--dry-run]
  ghjit list   <owner/repo> [--name N] [--max-pages 10]
  ghjit delete <owner/repo> <runner-id> [--dry-run]

create writes the runner's encoded_jit_config, which is a credential, to FILE
and nowhere else. FILE must not exist, is created with mode 0600 before
anything is asked of GitHub to register, and is refused inside a git work tree.
If it cannot be filled after the runner was registered, the runner is deleted.
A public repository is refused unless --allow-public: a fork's pull request
could reach the runner. A repository's default runner group is usually id 1.
An interrupted create can leave FILE behind, empty, which blocks a retry until
it is removed, and can leave the runner registered: check ghjit list.

--dry-run sends only reads and creates no file.

The token is read only from a file (default ~/.github-token, owner-only).
Exit status: 0 done, 2 refused, failed or incomplete.`

var (
	readToken = ghtoken.Read
	newClient = func(tok string) *ghclient.Client { return ghclient.New(tok, fleet.DefaultReserve) }
	// writeSecret is a variable so that a test can make the write fail.
	writeSecret = func(f *os.File, s string) error {
		if _, err := f.WriteString(s); err != nil {
			return err
		}
		return f.Sync()
	}
	// chmod is a variable so that a test can make it fail.
	chmod = (*os.File).Chmod
)

func main() {
	fleet.WarnIfStale(os.Stderr)
	cli.Run(RootCmd())
}

type opts struct {
	base, tokFile string
	allowHosts    []string

	name, workFolder, out string
	group                 int64
	labels                []string
	allowPublic, dryRun   bool
	maxPages              int
}

// RootCmd builds the command; tests drive it with SetArgs/SetOut/SetErr.
func RootCmd() *cobra.Command {
	o := &opts{}
	root := cli.New("ghjit create|list|delete <owner/repo>", "Manage a repository's single-use (JIT) self-hosted runners", longHelp)
	root.RunE = func(_ *cobra.Command, args []string) error {
		return cli.Unanswerable("want a verb: create, list or delete (got %q)", args)
	}
	pf := root.PersistentFlags()
	pf.StringVar(&o.base, "base", ghclient.APIBase, "API base URL (https; the host must be api.github.com or in --allow-host)")
	pf.StringArrayVar(&o.allowHosts, "allow-host", nil, "a GitHub Enterprise Server host the token may be sent to (repeatable)")
	pf.StringVar(&o.tokFile, "token-file", "", "file holding the token (default ~/.github-token)")

	sub := func(c *cobra.Command, nargs int, run func(*session, []string) error) *cobra.Command {
		use := c.Use
		c.Flags().SetInterspersed(true)
		c.RunE = func(cmd *cobra.Command, args []string) error {
			if len(args) != nargs {
				return cli.Unanswerable("usage: ghjit %s", use)
			}
			s, err := open(cmd, o, args[0])
			if err != nil {
				return cli.Wrap(err)
			}
			return cli.Wrap(run(s, args[1:]))
		}
		root.AddCommand(c)
		return c
	}

	create := sub(cli.New("create <owner/repo>", "Register a single-use runner and write its configuration to a file", longHelp), 1, (*session).create)
	f := create.Flags()
	f.StringVar(&o.name, "name", "", "runner name (required)")
	f.Int64Var(&o.group, "runner-group-id", 0, "runner group id (required; a repository's default group is usually 1)")
	f.StringSliceVar(&o.labels, "labels", nil, "1 to 100 labels (required)")
	f.StringVar(&o.workFolder, "work-folder", "_work", "working directory of the runner")
	f.StringVar(&o.out, "jitconfig-out", "", "file to create (0600) with the encoded_jit_config (required)")
	f.BoolVar(&o.allowPublic, "allow-public", false, "allow a public repository")
	f.BoolVar(&o.dryRun, "dry-run", false, "send only reads; create no file")

	list := sub(cli.New("list <owner/repo>", "List the repository's self-hosted runners", longHelp), 1, (*session).list)
	list.Flags().StringVar(&o.name, "name", "", "only the runner of this name")
	list.Flags().IntVar(&o.maxPages, "max-pages", 10, "pages of 100 to read before saying the list is incomplete")

	del := sub(cli.New("delete <owner/repo> <runner-id>", "Delete a self-hosted runner", longHelp), 2, (*session).delete)
	del.Flags().BoolVar(&o.dryRun, "dry-run", false, "send only reads; print what would be deleted")
	return root
}

// session is one validated invocation against one repository.
type session struct {
	*opts
	c      *ghclient.Client
	w      io.Writer
	repo   string // owner/name
	runner string // repos/<owner>/<name>/actions/runners
}

func open(cmd *cobra.Command, o *opts, arg string) (*session, error) {
	owner, repo, err := reponame.Split(arg)
	if err != nil {
		return nil, err
	}
	if err := apibase.Check(o.base, o.allowHosts); err != nil {
		return nil, err
	}
	tok, err := readToken(o.tokFile)
	if err != nil {
		return nil, err
	}
	c := newClient(tok)
	c.Base = o.base
	return &session{
		opts: o, c: c, w: cmd.OutOrStdout(),
		repo:   owner + "/" + repo,
		runner: "repos/" + owner + "/" + repo + "/actions/runners",
	}, nil
}

type runner struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	OS     string `json:"os"`
	Status string `json:"status"`
	Busy   bool   `json:"busy"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

func (r runner) line() string {
	labels := make([]string, len(r.Labels))
	for i, l := range r.Labels {
		labels[i] = l.Name
	}
	return fmt.Sprintf("%d\t%q\tos=%q\tstatus=%q\tbusy=%t\tlabels=%q", r.ID, r.Name, r.OS, r.Status, r.Busy, strings.Join(labels, ","))
}

// refused describes an answer that is not the wanted one. Only GitHub's
// "message" field is quoted, never the raw body.
func refused(what string, resp *ghclient.Response) error {
	var m struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(resp.Body, &m)
	if len(m.Message) > 300 {
		m.Message = m.Message[:300]
	}
	return fmt.Errorf("%s: HTTP %d %q", what, resp.Status, m.Message)
}

func (s *session) get(path string, into any) error {
	resp, err := s.c.Do(http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if resp.Status != http.StatusOK {
		return refused("GET "+path, resp)
	}
	if err := json.Unmarshal(resp.Body, into); err != nil {
		return fmt.Errorf("GET %s: unreadable answer: %w", path, err)
	}
	return nil
}

// runners reads up to maxPages pages and reports whether the whole list was
// read, with the total GitHub announced.
func (s *session) runners(name string, maxPages int) (all []runner, total int, complete bool, err error) {
	q := ""
	if name != "" {
		q = "&name=" + url.QueryEscape(name)
	}
	for page := 1; page <= maxPages; page++ {
		var r struct {
			Total   *int     `json:"total_count"`
			Runners []runner `json:"runners"`
		}
		if err := s.get(fmt.Sprintf("%s?per_page=%d&page=%d%s", s.runner, perPage, page, q), &r); err != nil {
			return all, total, false, err
		}
		if r.Total == nil {
			return all, total, false, errors.New("the runner list has no total_count")
		}
		total = *r.Total
		all = append(all, r.Runners...)
		if len(all) >= total {
			return all, total, true, nil
		}
		if len(r.Runners) == 0 {
			break
		}
	}
	return all, total, false, nil
}

func (s *session) list(_ []string) error {
	if s.maxPages < 1 {
		return fmt.Errorf("--max-pages %d: want 1 or more", s.maxPages)
	}
	all, total, complete, err := s.runners(s.name, s.maxPages)
	for _, r := range all {
		fmt.Fprintln(s.w, r.line())
	}
	if err != nil {
		return err
	}
	if !complete {
		return fmt.Errorf("the list is INCOMPLETE: read %d of %d runners (see --max-pages)", len(all), total)
	}
	fmt.Fprintf(s.w, "%d runner(s) in %s\n", len(all), s.repo)
	return nil
}

func (s *session) delete(args []string) error {
	id, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil || id <= 0 {
		return fmt.Errorf("runner id %q: want a positive number", args[0])
	}
	if s.dryRun {
		var r runner
		if err := s.get(fmt.Sprintf("%s/%d", s.runner, id), &r); err != nil {
			return err
		}
		fmt.Fprintf(s.w, "would delete runner %s\n", r.line())
		return nil
	}
	if err := s.remove(id); err != nil {
		return err
	}
	fmt.Fprintf(s.w, "deleted runner %d of %s\n", id, s.repo)
	return nil
}

func (s *session) remove(id int64) error {
	path := fmt.Sprintf("%s/%d", s.runner, id)
	resp, err := s.c.Do(http.MethodDelete, path, nil)
	if err != nil {
		return err
	}
	if resp.Status != http.StatusNoContent {
		return refused("DELETE "+path, resp)
	}
	return nil
}

func (s *session) checkCreate() error {
	switch {
	case strings.TrimSpace(s.name) == "":
		return errors.New("--name is required")
	case s.group <= 0:
		return errors.New("--runner-group-id is required and positive")
	case len(s.labels) < 1 || len(s.labels) > maxLabels:
		return fmt.Errorf("--labels wants 1 to %d labels, got %d", maxLabels, len(s.labels))
	case strings.TrimSpace(s.workFolder) == "":
		return errors.New("--work-folder must not be empty")
	case s.out == "":
		return errors.New("--jitconfig-out is required")
	}
	for _, l := range s.labels {
		if strings.TrimSpace(l) == "" {
			return errors.New("--labels holds an empty label")
		}
	}
	return nil
}

func (s *session) checkVisibility() error {
	var r struct {
		Private    *bool  `json:"private"`
		Visibility string `json:"visibility"`
	}
	if err := s.get("repos/"+s.repo, &r); err != nil {
		return fmt.Errorf("reading the visibility of %s: %w", s.repo, err)
	}
	if s.allowPublic {
		return nil
	}
	if r.Private == nil {
		return fmt.Errorf("%s: the answer does not say whether it is private; refusing", s.repo)
	}
	if !*r.Private || r.Visibility == "public" {
		return fmt.Errorf("%s is PUBLIC: a fork's pull request could reach a self-hosted runner; --allow-public to insist", s.repo)
	}
	return nil
}

// destination resolves path and refuses one that exists or sits inside a git
// work tree. The directory is resolved first, so a link into a work tree is
// seen for what it is.
func destination(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", fmt.Errorf("--jitconfig-out: %w", err)
	}
	for d := dir; ; d = filepath.Dir(d) {
		_, err := os.Lstat(filepath.Join(d, ".git"))
		if err == nil {
			return "", fmt.Errorf("--jitconfig-out %s: inside the git work tree at %s; a credential is not written there", path, d)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("--jitconfig-out: cannot tell whether %s is a git work tree: %w", d, err)
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	full := filepath.Join(dir, filepath.Base(abs))
	if _, err := os.Lstat(full); err == nil {
		return "", fmt.Errorf("--jitconfig-out %s: already exists; it is never overwritten", path)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("--jitconfig-out: %w", err)
	}
	return full, nil
}

func (s *session) create(_ []string) (err error) {
	if err := s.checkCreate(); err != nil {
		return err
	}
	dest, err := destination(s.out)
	if err != nil {
		return err
	}
	if err := s.checkVisibility(); err != nil {
		return err
	}
	if s.dryRun {
		fmt.Fprintf(s.w, "would register runner %q in %s (group %d, labels %q, work folder %q) and write its configuration to %s\n",
			s.name, s.repo, s.group, strings.Join(s.labels, ","), s.workFolder, dest)
		return nil
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("--jitconfig-out: %w", err)
	}
	done := false
	defer func() {
		_ = f.Close() // a second Close after success is harmless
		if !done {
			if rm := os.Remove(dest); rm != nil {
				err = errors.Join(err, fmt.Errorf("and %s could not be removed: %w", dest, rm))
			}
		}
	}()
	// The umask can only have narrowed the mode; make it exactly 0600.
	if err := chmod(f, 0o600); err != nil {
		return fmt.Errorf("--jitconfig-out: %w", err)
	}

	resp, err := s.c.Do(http.MethodPost, s.runner+"/generate-jitconfig", map[string]any{
		"name": s.name, "runner_group_id": s.group, "labels": s.labels, "work_folder": s.workFolder,
	})
	if err != nil {
		return s.postFailed(err)
	}
	switch {
	case resp.Status >= 500:
		return s.maybeRegistered(fmt.Sprintf("HTTP %d", resp.Status))
	case resp.Status >= 300:
		return refused("runner not registered", resp)
	}
	// Only a 201 says that this request created a runner. Any other 2xx (a
	// proxy's page), whatever it names, must not lead to deleting one.
	if resp.Status != http.StatusCreated {
		return s.maybeRegistered(fmt.Sprintf("HTTP %d", resp.Status))
	}
	var r struct {
		Runner runner `json:"runner"`
		Config string `json:"encoded_jit_config"`
	}
	// The decoder's error is dropped on purpose: it may quote the body.
	if json.Unmarshal(resp.Body, &r) != nil || r.Runner.ID <= 0 || r.Config == "" {
		return s.undo(r.Runner, fmt.Errorf("the runner was registered but the answer (HTTP %d) is unusable", resp.Status))
	}
	if err := writeSecret(f, r.Config); err != nil {
		return s.undo(r.Runner, fmt.Errorf("writing %s: %w", dest, err))
	}
	if err := f.Close(); err != nil {
		return s.undo(r.Runner, fmt.Errorf("closing %s: %w", dest, err))
	}
	done = true
	fmt.Fprintf(s.w, "registered runner %d %q in %s; configuration written to %s\n", r.Runner.ID, r.Runner.Name, s.repo, dest)
	return nil
}

// postFailed reports a POST that got no answer to read. The client's own
// refusals say nothing was registered. The access and rate limit ones quote the
// body, so their message is emptied and only the status is left. Any other error is not quoted at all: a
// transport error can carry bytes of the answer.
func (s *session) postFailed(err error) error {
	var access *ghclient.AccessError
	var limit *ghclient.RateLimitError
	if errors.As(err, &access) {
		access.Message = ""
	}
	if errors.As(err, &limit) {
		limit.Message = ""
	}
	if errors.Is(err, ghclient.ErrReserve) || errors.As(err, &access) || errors.As(err, &limit) {
		return fmt.Errorf("runner not registered: %w", err)
	}
	return s.maybeRegistered("no readable answer")
}

func (s *session) maybeRegistered(why string) error {
	return fmt.Errorf("the registration of runner %q failed (%s): it MAY be registered; check `ghjit list %s --name %q` and delete it", s.name, why, s.repo, s.name)
}

// undo deletes the runner just registered, whose configuration is lost. Only a
// 201 may ask for it: the name was free, so the runner of that name is ours. The
// answer's id is used when the answer also gives that name; an answer giving
// another name deletes nothing; otherwise the runner is found by name.
func (s *session) undo(got runner, cause error) error {
	s.c.Reserve = 0 // the clean-up is not what the reserve is kept from
	// The other name is not quoted: it is a byte string of the answer.
	if got.Name != "" && got.Name != s.name {
		return fmt.Errorf("%w; NOTHING was deleted: the answer gives runner %d another name than %q; check `ghjit list %s`", cause, got.ID, s.name, s.repo)
	}
	var id int64
	if got.Name == s.name {
		id = got.ID
	}
	if id <= 0 {
		all, _, _, err := s.runners(s.name, 1)
		if err != nil {
			return fmt.Errorf("%w; DELETION FAILED, runner %q of %s is still registered: %w", cause, s.name, s.repo, err)
		}
		for _, r := range all {
			if r.Name == s.name {
				id = r.ID
			}
		}
		if id <= 0 {
			return fmt.Errorf("%w; DELETION FAILED, no runner %q was found in %s: check `ghjit list %s`", cause, s.name, s.repo, s.repo)
		}
	}
	if err := s.remove(id); err != nil {
		return fmt.Errorf("%w; DELETION FAILED, runner %d %q of %s is still registered: %w", cause, id, s.name, s.repo, err)
	}
	return fmt.Errorf("%w; runner %d was deleted", cause, id)
}
