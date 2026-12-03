package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/instanceactions"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/spf13/cobra"
)

// rebootPoll is the interval between two looks at a rebooting server; a
// variable so tests do not sleep.
var rebootPoll = 5 * time.Second

// actionEventsVersion is the compute microversion from which the owner of a
// server (not only an administrator) sees the events of an instance action:
// https://docs.openstack.org/api-ref/compute/#show-server-action-details
const actionEventsVersion = "2.51"

type rebootOpts struct {
	ID, Server          string
	Hard, Confirm, Wait bool
	AllowStatus         []string
	Timeout             time.Duration
}

// validate refuses the forms that could name more than one server: the server
// is one exact id and its exact name.
func (o rebootOpts) validate() error {
	if o.ID == "" || o.Server == "" {
		return errors.New("--id and --server are required: a server is rebooted by its id AND its name")
	}
	if strings.ContainsAny(o.ID+o.Server, "*?[]") {
		return errors.New("--id and --server are exact: no wildcard")
	}
	if o.Timeout <= 0 {
		return errors.New("--timeout must be positive")
	}
	return nil
}

// statusAllowed: an ACTIVE server is rebooted; any other status only when it is
// named by --allow-status. A HARD reboot of a SHUTOFF server powers it on, and a
// reboot in VERIFY_RESIZE or SHELVED_OFFLOADED is not what anyone asked for.
func (o rebootOpts) statusAllowed(status string) bool {
	if status == "ACTIVE" {
		return true
	}
	for _, s := range o.AllowStatus {
		if strings.EqualFold(strings.TrimSpace(s), status) {
			return true
		}
	}
	return false
}

func rebootCmd(cloud *string) *cobra.Command {
	var o rebootOpts
	c := &cobra.Command{
		Use:   "reboot",
		Short: "reboot one ACTIVE server by id and name (SOFT, or HARD with --hard); dry run unless --confirm; --wait until ACTIVE again",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			if err := o.validate(); err != nil {
				return err
			}
			return reboot(cmd.Context(), *cloud, o, cmd.OutOrStdout())
		},
	}
	f := c.Flags()
	f.StringVar(&o.ID, "id", "", "server id (exact, required)")
	f.StringVar(&o.Server, "server", "", "server name (exact, required, must match the id's server)")
	f.BoolVar(&o.Hard, "hard", false, "HARD reboot (power cycle) instead of the default SOFT one (guest OS restart)")
	f.BoolVar(&o.Confirm, "confirm", false, "act; without it the target is printed and nothing is sent")
	f.BoolVar(&o.Wait, "wait", false, "wait until the server is ACTIVE again, with evidence that Nova accepted and processed the request (not that the reboot itself ran); a server not ACTIVE at the start is witnessed by its instance action alone, which needs compute microversion 2.51, so below it the wait times out; exits nonzero when --timeout passes first")
	f.StringSliceVar(&o.AllowStatus, "allow-status", nil, "also reboot a server in these statuses (comma-separated, e.g. SHUTOFF,ERROR); by default only ACTIVE")
	f.DurationVar(&o.Timeout, "timeout", 10*time.Minute, "bound of the --wait")
	return c
}

// reboot is the Nova reboot action, POST /servers/{id}/action with
// {"reboot":{"type":"SOFT"|"HARD"}}:
// https://docs.openstack.org/api-ref/compute/#reboot-server-reboot-action
func reboot(ctx context.Context, cloud string, o rebootOpts, w io.Writer) error {
	c, err := connect(ctx, cloud)
	if err != nil {
		return err
	}
	ss, err := collect(ctx, servers.List(c.compute, servers.ListOpts{}), servers.ExtractServers)
	if err != nil {
		return err
	}
	var srv servers.Server
	found := false
	for _, s := range ss {
		if s.ID == o.ID {
			srv, found = s, true
		}
	}
	if !found {
		return fmt.Errorf("no server has id %q", o.ID)
	}
	if srv.Name != o.Server {
		return fmt.Errorf("server %s is named %q, not %q: refusing", o.ID, srv.Name, o.Server)
	}
	if !o.statusAllowed(srv.Status) {
		return fmt.Errorf("server %s is %s: only an ACTIVE server is rebooted (--allow-status %s to override)", srv.Name, srv.Status, srv.Status)
	}
	kind := servers.SoftReboot
	if o.Hard {
		kind = servers.HardReboot
	}
	fmt.Fprintf(w, "plan: %s reboot server %s id=%s status=%s\n", kind, srv.Name, srv.ID, srv.Status)
	if !o.Confirm {
		fmt.Fprintln(w, "dry run: nothing sent; pass --confirm to act")
		return nil
	}
	res := servers.Reboot(ctx, c.compute, srv.ID, servers.RebootOpts{Type: kind})
	if err := res.ExtractErr(); err != nil {
		return fmt.Errorf("reboot %s: %w", srv.Name, err)
	}
	reqID := res.Header.Get("X-Openstack-Request-Id")
	if reqID == "" {
		reqID = res.Header.Get("X-Compute-Request-Id")
	}
	fmt.Fprintf(w, "reboot sent: %s %s id=%s request=%s\n", kind, srv.Name, srv.ID, reqID)
	if !o.Wait {
		return nil
	}
	return waitRebooted(ctx, c, srv, reqID, o.Timeout, w)
}

// actionVerdict reads the instance action of our own request: "ok" when it has
// events and all succeeded, "failed" when one failed, "" when it says nothing yet
// (no request id, no events, unreadable).
func actionVerdict(ctx context.Context, c *clients, srvID, reqID string) string {
	if reqID == "" {
		return ""
	}
	ic := *c.compute
	ic.Microversion = actionEventsVersion
	d, err := instanceactions.Get(ctx, &ic, srvID, url.PathEscape(reqID)).Extract()
	if err != nil || d.Events == nil || len(*d.Events) == 0 {
		return ""
	}
	for _, e := range *d.Events {
		if strings.EqualFold(e.Result, "Error") {
			return "failed"
		}
	}
	for _, e := range *d.Events {
		if !strings.EqualFold(e.Result, "Success") {
			return ""
		}
	}
	return "ok"
}

// waitRebooted polls until the server is ACTIVE with a witness that Nova
// accepted and processed our request (Nova swallows a failed reboot of a running
// server, so Success does not prove the guest restarted): the status was seen away from ACTIVE (REBOOT, HARD_REBOOT), or the
// instance action of our request id reports all its events successful. A 202
// that fails on the compute node leaves the server ACTIVE and shows an Error
// event, which ends the wait with a failure. A read error is kept and retried
// until the deadline; the first read is taken at once, so even a --timeout
// below the poll interval reads.
func waitRebooted(ctx context.Context, c *clients, srv servers.Server, reqID string, timeout time.Duration, w io.Writer) error {
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var lastStatus string
	var lastErr error
	away, errAfterOK := false, false
	// A server that started away from ACTIVE shows that status before, during and
	// after the reboot as far as Nova's state map goes (an ERROR server keeps
	// reporting ERROR while it reboots), so only its instance action can witness.
	startedAway := srv.Status != "ACTIVE"
	for {
		cur, err := servers.Get(dctx, c.compute, srv.ID).Extract()
		switch {
		case err != nil:
			// A read cut short by our own deadline must not hide the real error.
			if lastErr == nil || dctx.Err() == nil {
				lastErr = err
			}
		case cur.Status == "ERROR":
			lastErr = nil
			lastStatus = cur.Status
			if srv.Status != "ERROR" {
				return fmt.Errorf("server %s is in status ERROR after the reboot", srv.Name)
			}
			// Started in ERROR: keep polling while the action is unfinished.
			switch actionVerdict(dctx, c, srv.ID, reqID) {
			case "failed":
				return fmt.Errorf("the reboot of %s failed: its instance action %s reports an Error event", srv.Name, reqID)
			case "ok":
				// Nova sets ACTIVE and only then finishes the event, so an ERROR read
				// just before an ok action read may be a race: read the status once
				// more before failing.
				if errAfterOK {
					return fmt.Errorf("server %s is in status ERROR after the reboot", srv.Name)
				}
				errAfterOK = true
			}
		default:
			lastErr = nil
			lastStatus = cur.Status
			// Only an ERROR read ADJACENT to an ok action may be re-read once.
			errAfterOK = false
			if cur.Status != "ACTIVE" {
				away = true
			} else {
				v := actionVerdict(dctx, c, srv.ID, reqID)
				if v == "failed" {
					return fmt.Errorf("the reboot of %s failed: its instance action %s reports an Error event", srv.Name, reqID)
				}
				if v == "ok" || (away && !startedAway) {
					fmt.Fprintf(w, "rebooted: %s is ACTIVE\n", srv.Name)
					return nil
				}
			}
		}
		select {
		case <-dctx.Done():
			if errors.Is(ctx.Err(), context.Canceled) {
				return fmt.Errorf("wait for %s cancelled: %w", srv.Name, ctx.Err())
			}
			if ctx.Err() != nil {
				return fmt.Errorf("wait for %s ended by the caller's deadline: %w", srv.Name, ctx.Err())
			}
			msg := fmt.Sprintf("timeout after %s: server %s did not become ACTIVE again with evidence of a reboot (last status %q, status seen away from ACTIVE: %t", timeout, srv.Name, lastStatus, away)
			if lastErr != nil && !errors.Is(lastErr, context.DeadlineExceeded) {
				msg += fmt.Sprintf(", last read error: %v", lastErr)
			}
			return errors.New(msg + ")")
		case <-time.After(rebootPoll):
		}
	}
}
