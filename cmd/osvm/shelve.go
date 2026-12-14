package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/spf13/cobra"
)

// shelvePoll is the interval between two looks at a shelving or unshelving
// server; a variable so tests do not sleep.
var shelvePoll = 5 * time.Second

const (
	statusShelved    = "SHELVED"
	statusOffloaded  = "SHELVED_OFFLOADED"
	coresHeld        = "its cores are STILL held by the project quota (only SHELVED_OFFLOADED releases them; --offload does it)"
	coresReleased    = "its cores are released from the project quota; its disks are kept"
	coresNotRead     = "state not read; the cores are released from the quota only once the server is SHELVED_OFFLOADED"
	shelveWaitBound  = "--timeout must be positive"
	shelveNeedsBoth  = "--server-id and --server-name are required: a server is %s by its id AND its name"
	shelveNoWildcard = "--server-id and --server-name are exact: no wildcard"
)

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
	if strings.ContainsAny(o.ID+o.Name, "*?[]") {
		return errors.New(shelveNoWildcard)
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
		Short: "shelve one ACTIVE or SHUTOFF server by id and name, keeping its disks; --offload releases its cores from the quota; dry run unless --confirm",
		Long: "Shelve snapshots the server (an image-backed one) or keeps its volumes, then Nova stops it. Only the state SHELVED_OFFLOADED\n" +
			"frees the server's cores in the project quota: a plain SHELVED server still holds them. Nova offloads a shelved server by itself\n" +
			"after shelved_offload_time (the default is immediately, but a deployment may keep it SHELVED for a while); --offload calls\n" +
			"shelveOffload once the server is SHELVED. The output says which state the server reached and whether its cores are released.\n" +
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
	f.BoolVar(&o.Wait, "wait", false, "wait until the server is SHELVED or SHELVED_OFFLOADED and say which, bounded by --timeout; exits nonzero on ERROR or timeout")
	f.BoolVar(&o.Offload, "offload", false, "also call shelveOffload once the server is SHELVED, if Nova has not offloaded it itself (implies --wait); this is what frees the cores")
	f.DurationVar(&o.Timeout, "timeout", 10*time.Minute, "bound of each wait")
	return c
}

func unshelveCmd(cloud *string) *cobra.Command {
	var o shelveOpts
	c := &cobra.Command{
		Use:   "unshelve",
		Short: "unshelve one SHELVED or SHELVED_OFFLOADED server by id and name; dry run unless --confirm; --wait until ACTIVE",
		Long: "Unshelve restores the server and needs its cores back: when the project quota has no room Nova answers 403 and the server stays\n" +
			"shelved. Nova API: https://docs.openstack.org/api-ref/compute/#unshelve-restore-shelved-server-unshelve-action",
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
	f.BoolVar(&o.Wait, "wait", false, "wait until the server is ACTIVE, bounded by --timeout; exits nonzero on ERROR or timeout")
	f.DurationVar(&o.Timeout, "timeout", 10*time.Minute, "bound of the --wait")
	return c
}

// findServer returns the one server with this id, refusing a name that differs.
func findServer(ctx context.Context, c *clients, id, name string) (servers.Server, error) {
	ss, err := collect(ctx, servers.List(c.compute, servers.ListOpts{}), servers.ExtractServers)
	if err != nil {
		return servers.Server{}, err
	}
	for _, s := range ss {
		if s.ID != id {
			continue
		}
		if s.Name != name {
			return servers.Server{}, fmt.Errorf("server %s is named %q, not %q: refusing", id, s.Name, name)
		}
		return s, nil
	}
	return servers.Server{}, fmt.Errorf("no server has id %q", id)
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
	if srv.Status != "ACTIVE" && srv.Status != "SHUTOFF" {
		return fmt.Errorf("server %s is %s: only an ACTIVE or SHUTOFF server is shelved", srv.Name, srv.Status)
	}
	fmt.Fprintf(w, "plan: shelve server %s id=%s status=%s offload=%t\n", srv.Name, srv.ID, srv.Status, o.Offload)
	if !o.Confirm {
		fmt.Fprintln(w, "dry run: nothing sent; pass --confirm to act")
		return nil
	}
	if err := servers.Shelve(ctx, c.compute, srv.ID).ExtractErr(); err != nil {
		return fmt.Errorf("shelve %s: %w", srv.Name, err)
	}
	fmt.Fprintf(w, "shelve sent: %s id=%s\n", srv.Name, srv.ID)
	if !o.Wait && !o.Offload {
		fmt.Fprintf(w, "%s\n", coresNotRead)
		return nil
	}
	got, err := pollServerStatus(ctx, c, srv, o.Timeout, "SHELVED or SHELVED_OFFLOADED", func(s string) bool { return s == statusShelved || s == statusOffloaded })
	if err != nil {
		return err
	}
	if got == statusShelved && o.Offload {
		if err := servers.ShelveOffload(ctx, c.compute, srv.ID).ExtractErr(); err != nil {
			return fmt.Errorf("shelve-offload %s: %w (the server stays SHELVED and %s)", srv.Name, err, coresHeld)
		}
		fmt.Fprintf(w, "shelve-offload sent: %s id=%s\n", srv.Name, srv.ID)
		got, err = pollServerStatus(ctx, c, srv, o.Timeout, statusOffloaded, func(s string) bool { return s == statusOffloaded })
		if err != nil {
			return err
		}
	}
	if got == statusOffloaded {
		fmt.Fprintf(w, "shelved: %s is %s: %s\n", srv.Name, got, coresReleased)
		return nil
	}
	fmt.Fprintf(w, "shelved: %s is %s: %s\n", srv.Name, got, coresHeld)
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
			return fmt.Errorf("unshelve %s: Nova answered 403, most likely the project's cores quota has no room for it (the server stays %s): %w", srv.Name, srv.Status, err)
		}
		return fmt.Errorf("unshelve %s: %w", srv.Name, err)
	}
	fmt.Fprintf(w, "unshelve sent: %s id=%s\n", srv.Name, srv.ID)
	if !o.Wait {
		return nil
	}
	if _, err := pollServerStatus(ctx, c, srv, o.Timeout, "ACTIVE", func(s string) bool { return s == "ACTIVE" }); err != nil {
		return err
	}
	fmt.Fprintf(w, "unshelved: %s is ACTIVE\n", srv.Name)
	return nil
}

// pollServerStatus polls the server until ok accepts its status. ERROR ends the wait
// at once; a read error is kept and retried until the deadline, and the first
// read is taken at once so even a --timeout below the poll interval reads.
func pollServerStatus(ctx context.Context, c *clients, srv servers.Server, timeout time.Duration, what string, ok func(string) bool) (string, error) {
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
			if ok(cur.Status) {
				return cur.Status, nil
			}
			if cur.Status == "ERROR" {
				return "", fmt.Errorf("server %s is in status ERROR while waiting for %s", srv.Name, what)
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
