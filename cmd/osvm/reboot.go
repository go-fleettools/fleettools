package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/spf13/cobra"
)

// rebootPoll is the interval between two looks at a rebooting server; a
// variable so tests do not sleep.
var rebootPoll = 5 * time.Second

type rebootOpts struct {
	ID, Server          string
	Hard, Confirm, Wait bool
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

func rebootCmd(cloud *string) *cobra.Command {
	var o rebootOpts
	c := &cobra.Command{
		Use:   "reboot",
		Short: "reboot one server by id and name (SOFT, or HARD with --hard); dry run unless --confirm; --wait until ACTIVE again",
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
	f.BoolVar(&o.Wait, "wait", false, "poll until the server is ACTIVE again; exits nonzero when --timeout passes first")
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
	kind := servers.SoftReboot
	if o.Hard {
		kind = servers.HardReboot
	}
	fmt.Fprintf(w, "plan: %s reboot server %s id=%s status=%s\n", kind, srv.Name, srv.ID, srv.Status)
	if !o.Confirm {
		fmt.Fprintln(w, "dry run: nothing sent; pass --confirm to act")
		return nil
	}
	if err := servers.Reboot(ctx, c.compute, srv.ID, servers.RebootOpts{Type: kind}).ExtractErr(); err != nil {
		return fmt.Errorf("reboot %s: %w", srv.Name, err)
	}
	fmt.Fprintf(w, "reboot sent: %s %s id=%s\n", kind, srv.Name, srv.ID)
	if !o.Wait {
		return nil
	}
	return waitActiveAgain(ctx, c, srv, o.Timeout, w)
}

// waitActiveAgain polls until the server is ACTIVE. Nova may still report
// ACTIVE for a moment after accepting the action, so the first reading is
// taken after one poll interval; an ERROR status ends the wait at once.
func waitActiveAgain(ctx context.Context, c *clients, srv servers.Server, timeout time.Duration, w io.Writer) error {
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	last := ""
	for {
		select {
		case <-dctx.Done():
			return fmt.Errorf("timeout after %s: server %s did not become ACTIVE again (last status %q)", timeout, srv.Name, last)
		case <-time.After(rebootPoll):
		}
		cur, err := servers.Get(dctx, c.compute, srv.ID).Extract()
		if err != nil {
			if dctx.Err() != nil {
				continue
			}
			return fmt.Errorf("wait for %s: %w", srv.Name, err)
		}
		last = cur.Status
		if cur.Status == "ERROR" {
			return fmt.Errorf("server %s is in status ERROR after the reboot", srv.Name)
		}
		if cur.Status == "ACTIVE" {
			fmt.Fprintf(w, "rebooted: %s is ACTIVE\n", srv.Name)
			return nil
		}
	}
}
