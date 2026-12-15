package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/gophercloud/gophercloud/v2"
	cquotas "github.com/gophercloud/gophercloud/v2/openstack/compute/v2/quotasets"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/spf13/cobra"
)

// shelvePoll is the interval between two looks at a shelving or unshelving
// server; a variable so tests do not sleep.
var shelvePoll = 5 * time.Second

const (
	statusShelved   = "SHELVED"
	statusOffloaded = "SHELVED_OFFLOADED"
	coresNotRead    = "cores not measured: pass --wait to read the project's cores in use before and after"
	shelveWaitBound = "--timeout must be positive"
	shelveNeedsBoth = "--server-id and --server-name are required: a server is %s by its id AND its name"
	shelveBadID     = "--server-id %q is not a server id: only letters, digits, '-' and '_' are accepted"
	shelveNoWild    = "--server-id and --server-name are exact: no wildcard"
	shelveStates    = "only an ACTIVE, SHUTOFF, PAUSED or SUSPENDED server is shelved"
)

// serverIDPattern is what a server id may hold; the id goes into a URL path,
// so nothing else is sent.
var serverIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// shelveOpts are the flags of shelve and unshelve (Offload is shelve only).
type shelveOpts struct {
	ID, Name               string
	Confirm, Wait, Offload bool
	Timeout                time.Duration
}

// validate refuses the forms that could name more than one server: the server
// is one exact id and its exact name. verb is "shelved" or "unshelved".
func (o shelveOpts) validate(verb string) error {
	if o.ID == "" || o.Name == "" {
		return fmt.Errorf(shelveNeedsBoth, verb)
	}
	// Refused as in delete, reboot and floating: a server really named "web*"
	// would otherwise pass the exact compare, and the fleet's rule is that an
	// osvm selector never looks like a pattern.
	if strings.ContainsAny(o.ID+o.Name, "*?[]") {
		return errors.New(shelveNoWild)
	}
	if !serverIDPattern.MatchString(o.ID) {
		return fmt.Errorf(shelveBadID, o.ID)
	}
	if o.Timeout <= 0 {
		return errors.New(shelveWaitBound)
	}
	return nil
}

func shelveCmd(cloud *string) *cobra.Command {
	var o shelveOpts
	c := &cobra.Command{
		Use:   "shelve",
		Short: "shelve one ACTIVE, SHUTOFF, PAUSED or SUSPENDED server by id and name, keeping its disks; --offload frees its host; dry run unless --confirm",
		Long: "Shelve snapshots the server (an image-backed one) or keeps its volumes, then Nova stops it. Only SHELVED_OFFLOADED frees the\n" +
			"server's resources on the compute host. Whether that also lowers the project's cores quota depends on the cloud: with Nova's default\n" +
			"(legacy) quota counting a shelved server still counts, and only a cloud that counts usage in placement releases the cores. So the\n" +
			"command reads the project's cores in use before and after (with --wait or --offload) and prints both numbers: it says\n" +
			"\"released\" only when the number dropped, and says plainly when it did not.\n" +
			"Nova offloads a shelved server by itself after shelved_offload_time; --offload calls shelveOffload once the server is SHELVED.\n" +
			"A server already SHELVED is not shelved again: with --offload it is offloaded now, without it nothing is sent. A server already\n" +
			"SHELVED_OFFLOADED is a success that sends nothing.\n" +
			"Nova API: https://docs.openstack.org/api-ref/compute/#shelve-server-shelve-action",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			if err := o.validate("shelved"); err != nil {
				return err
			}
			return shelve(cmd.Context(), *cloud, o, cmd.OutOrStdout())
		},
	}
	f := c.Flags()
	f.StringVar(&o.ID, "server-id", "", "server id (exact, required)")
	f.StringVar(&o.Name, "server-name", "", "server name (exact, required, must match the id's server)")
	f.BoolVar(&o.Confirm, "confirm", false, "act; without it the target is printed and nothing is sent")
	f.BoolVar(&o.Wait, "wait", false, "wait until the server is SHELVED or SHELVED_OFFLOADED and its task is over, print the project's cores in use before and after, bounded by --timeout; exits nonzero on ERROR or timeout")
	f.BoolVar(&o.Offload, "offload", false, "also call shelveOffload once the server is SHELVED, if Nova has not offloaded it itself (implies --wait); frees the compute host, and the quota only where the cloud counts it so")
	f.DurationVar(&o.Timeout, "timeout", 10*time.Minute, "bound of each wait")
	return c
}

func unshelveCmd(cloud *string) *cobra.Command {
	var o shelveOpts
	c := &cobra.Command{
		Use:   "unshelve",
		Short: "unshelve one SHELVED or SHELVED_OFFLOADED server by id and name; dry run unless --confirm; --wait until ACTIVE",
		Long: "Unshelve restores the server. Nova answers 403 when it refuses the request, for instance when the project's quota has no room\n" +
			"for the server's cores; the server then stays shelved. Nova API: https://docs.openstack.org/api-ref/compute/#unshelve-restore-shelved-server-unshelve-action",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			if err := o.validate("unshelved"); err != nil {
				return err
			}
			return unshelve(cmd.Context(), *cloud, o, cmd.OutOrStdout())
		},
	}
	f := c.Flags()
	f.StringVar(&o.ID, "server-id", "", "server id (exact, required)")
	f.StringVar(&o.Name, "server-name", "", "server name (exact, required, must match the id's server)")
	f.BoolVar(&o.Confirm, "confirm", false, "act; without it the target is printed and nothing is sent")
	f.BoolVar(&o.Wait, "wait", false, "wait until the server is ACTIVE, bounded by --timeout; exits nonzero on ERROR, on a fall back to SHELVED, or on timeout")
	f.DurationVar(&o.Timeout, "timeout", 10*time.Minute, "bound of the --wait")
	return c
}

// findServer reads the one server with this id and refuses a name that differs.
func findServer(ctx context.Context, c *clients, id, name string) (servers.Server, error) {
	s, err := servers.Get(ctx, c.compute, id).Extract()
	if err != nil {
		if gophercloud.ResponseCodeIs(err, 404) {
			return servers.Server{}, fmt.Errorf("no server has id %q", id)
		}
		return servers.Server{}, err
	}
	if s.Name != name {
		return servers.Server{}, fmt.Errorf("server %s is named %q, not %q: refusing", id, s.Name, name)
	}
	return *s, nil
}

// usedCores reads the project's compute cores in use, the number the quota
// command prints.
func usedCores(ctx context.Context, c *clients) (int, error) {
	d, err := cquotas.GetDetail(ctx, c.compute, projectID(c.provider)).Extract()
	if err != nil {
		return 0, err
	}
	return d.Cores.InUse, nil
}

// coresVerdict says what the two readings of the cores in use show; a failed
// reading is "not measured", never a guess.
func coresVerdict(before, after int, bErr, aErr error) string {
	if bErr != nil || aErr != nil {
		return "project cores in use not measured (a read failed)"
	}
	if after < before {
		return fmt.Sprintf("project cores in use %d -> %d: the quota is released", before, after)
	}
	return fmt.Sprintf("project cores in use %d -> %d: the quota is NOT released; this cloud counts shelved servers against it", before, after)
}

func shelve(ctx context.Context, cloud string, o shelveOpts, w io.Writer) error {
	c, err := connect(ctx, cloud)
	if err != nil {
		return err
	}
	srv, err := findServer(ctx, c, o.ID, o.Name)
	if err != nil {
		return err
	}
	send := true
	if srv.Status == statusOffloaded {
		fmt.Fprintf(w, "%s is already %s: nothing to do\n", srv.Name, srv.Status)
		return nil
	}
	if srv.Status == statusShelved {
		if !o.Offload {
			fmt.Fprintf(w, "%s is already %s: nothing sent; pass --offload to offload it\n", srv.Name, srv.Status)
			return nil
		}
		send = false
	} else if srv.Status != "PAUSED" && srv.Status != "SUSPENDED" {
		if srv.Status != "ACTIVE" && srv.Status != "SHUTOFF" {
			return fmt.Errorf("server %s is %s: %s", srv.Name, srv.Status, shelveStates)
		}
	}
	fmt.Fprintf(w, "plan: shelve server %s id=%s status=%s offload=%t\n", srv.Name, srv.ID, srv.Status, o.Offload)
	if !o.Confirm {
		fmt.Fprintln(w, "dry run: nothing sent; pass --confirm to act")
		return nil
	}
	wait := o.Wait || o.Offload
	var before int
	var bErr error
	if wait {
		before, bErr = usedCores(ctx, c)
	}
	if send {
		if err := servers.Shelve(ctx, c.compute, srv.ID).ExtractErr(); err != nil {
			return fmt.Errorf("shelve %s: %w", srv.Name, err)
		}
		fmt.Fprintf(w, "shelve sent: %s id=%s\n", srv.Name, srv.ID)
	}
	if !wait {
		fmt.Fprintf(w, "%s\n", coresNotRead)
		return nil
	}
	never := func(string) bool { return false }
	got := srv.Status
	if send {
		got, err = pollServerStatus(ctx, c, srv, o.Timeout, "SHELVED or SHELVED_OFFLOADED", func(s string) bool { return s == statusShelved || s == statusOffloaded }, never)
		if err != nil {
			return err
		}
	}
	if got == statusShelved && o.Offload {
		err := servers.ShelveOffload(ctx, c.compute, srv.ID).ExtractErr()
		switch {
		case err == nil:
			fmt.Fprintf(w, "shelve-offload sent: %s id=%s\n", srv.Name, srv.ID)
		case gophercloud.ResponseCodeIs(err, 409):
			// Nova is offloading it itself right now: keep waiting.
			fmt.Fprintf(w, "shelve-offload refused with 409 (Nova is already offloading %s): waiting for %s\n", srv.Name, statusOffloaded)
		default:
			return fmt.Errorf("shelve-offload %s: %w (the server stays SHELVED)", srv.Name, err)
		}
		got, err = pollServerStatus(ctx, c, srv, o.Timeout, statusOffloaded, func(s string) bool { return s == statusOffloaded }, never)
		if err != nil {
			return err
		}
	}
	after, aErr := usedCores(ctx, c)
	verdict := coresVerdict(before, after, bErr, aErr)
	if got == statusOffloaded {
		fmt.Fprintf(w, "shelved: %s is %s: %s\n", srv.Name, got, verdict)
		return nil
	}
	fmt.Fprintf(w, "shelved: %s is %s: %s (--offload frees the compute host)\n", srv.Name, got, verdict)
	return nil
}

func unshelve(ctx context.Context, cloud string, o shelveOpts, w io.Writer) error {
	c, err := connect(ctx, cloud)
	if err != nil {
		return err
	}
	srv, err := findServer(ctx, c, o.ID, o.Name)
	if err != nil {
		return err
	}
	if srv.Status != statusShelved && srv.Status != statusOffloaded {
		return fmt.Errorf("server %s is %s: only a SHELVED or SHELVED_OFFLOADED server is unshelved", srv.Name, srv.Status)
	}
	fmt.Fprintf(w, "plan: unshelve server %s id=%s status=%s\n", srv.Name, srv.ID, srv.Status)
	if !o.Confirm {
		fmt.Fprintln(w, "dry run: nothing sent; pass --confirm to act")
		return nil
	}
	if err := servers.Unshelve(ctx, c.compute, srv.ID, servers.UnshelveOpts{}).ExtractErr(); err != nil {
		if gophercloud.ResponseCodeIs(err, 403) {
			return fmt.Errorf("unshelve %s: Nova answered 403 (a refusal, often the project's quota having no room for the server; the server stays %s): %w", srv.Name, srv.Status, err)
		}
		return fmt.Errorf("unshelve %s: %w", srv.Name, err)
	}
	fmt.Fprintf(w, "unshelve sent: %s id=%s\n", srv.Name, srv.ID)
	if !o.Wait {
		return nil
	}
	back := func(s string) bool { return s == statusShelved || s == statusOffloaded }
	if _, err := pollServerStatus(ctx, c, srv, o.Timeout, "ACTIVE", func(s string) bool { return s == "ACTIVE" }, back); err != nil {
		return err
	}
	fmt.Fprintf(w, "unshelved: %s is ACTIVE\n", srv.Name)
	return nil
}

// pollServerStatus polls the server until ok accepts its status AND Nova has no
// task left on it (a status is final only when OS-EXT-STS:task_state is empty).
// ERROR ends the wait at once, and so does a status for which back is true with
// no task left (the operation ended and the server is where it began). A read
// error is kept and retried until the deadline, and the first read is taken at
// once so even a --timeout below the poll interval reads.
func pollServerStatus(ctx context.Context, c *clients, srv servers.Server, timeout time.Duration, what string, ok, back func(string) bool) (string, error) {
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var lastStatus string
	var lastErr error
	for {
		cur, err := servers.Get(dctx, c.compute, srv.ID).Extract()
		if err != nil {
			if lastErr == nil || dctx.Err() == nil {
				lastErr = err
			}
		} else {
			lastErr = nil
			lastStatus = cur.Status
			if cur.Status == "ERROR" {
				return "", fmt.Errorf("server %s is in status ERROR while waiting for %s", srv.Name, what)
			}
			if cur.TaskState == "" {
				if ok(cur.Status) {
					return cur.Status, nil
				}
				if back(cur.Status) {
					return "", fmt.Errorf("server %s is back to %s without a task: the operation failed on the compute side (waiting for %s)", srv.Name, cur.Status, what)
				}
			}
		}
		select {
		case <-dctx.Done():
			if ctx.Err() != nil {
				return "", fmt.Errorf("wait for %s ended by the caller: %w", srv.Name, ctx.Err())
			}
			msg := fmt.Sprintf("timeout after %s: server %s did not reach %s (last status %q", timeout, srv.Name, what, lastStatus)
			if lastErr != nil && !errors.Is(lastErr, context.DeadlineExceeded) {
				msg += fmt.Sprintf(", last read error: %v", lastErr)
			}
			return "", errors.New(msg + ")")
		case <-time.After(shelvePoll):
		}
	}
}
