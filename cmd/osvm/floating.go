package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/layer3/floatingips"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/layer3/routers"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/ports"
	"github.com/spf13/cobra"
)

type floatingOpts struct {
	ServerID, ServerName     string
	Release, Delete, Confirm bool
	Timeout                  time.Duration
}

// validate: the server is one exact id AND its exact name, as for delete and
// reboot; --delete only goes with --release.
func (o floatingOpts) validate() error {
	if o.ServerID == "" || o.ServerName == "" {
		return errors.New("--server-id and --server-name are required: a server is named by its id AND its name")
	}
	if strings.ContainsAny(o.ServerID+o.ServerName, "*?[]") {
		return errors.New("--server-id and --server-name are exact: no wildcard")
	}
	if o.Delete && !o.Release {
		return errors.New("--delete only goes with --release")
	}
	if o.Timeout <= 0 {
		return errors.New("--timeout must be positive")
	}
	return nil
}

func floatingCmd(cloud *string) *cobra.Command {
	var o floatingOpts
	c := &cobra.Command{
		Use:   "floating",
		Short: "give one private-network server a floating IP (dry run unless --confirm); --release takes it back",
		Long: `floating gives ONE server a floating IP, to point DNS A records at it.

The server is named by --server-id AND --server-name, both exact, and must have
exactly one port and no floating IP yet. An UNASSIGNED floating IP of the
project on the external network of the router that serves the port's subnet is
reused first (the lowest address when several are free, and the plan says
which); otherwise one is allocated from that network. A server whose subnet has
no router, or routers to several external networks, is refused.

Without --confirm the plan is printed and nothing changes. With --confirm the
address is printed once the floating IP is ACTIVE (bounded by --timeout).

--release is the way back: it disassociates the floating IP(s) of that server
(dry run too). The address itself is kept in the project for reuse unless
--delete is given.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			if err := o.validate(); err != nil {
				return err
			}
			return floatingServer(cmd.Context(), *cloud, o, cmd.OutOrStdout())
		},
	}
	f := c.Flags()
	f.StringVar(&o.ServerID, "server-id", "", "server id (exact, required)")
	f.StringVar(&o.ServerName, "server-name", "", "server name (exact, required, must match the id's server)")
	f.BoolVar(&o.Release, "release", false, "disassociate the server's floating IP instead of giving it one")
	f.BoolVar(&o.Delete, "delete", false, "with --release: also delete the floating IP (default: keep it for reuse)")
	f.BoolVar(&o.Confirm, "confirm", false, "act; without it the plan is printed and nothing changes")
	f.DurationVar(&o.Timeout, "timeout", 5*time.Minute, "bound of the wait for the floating IP to be ACTIVE")
	return c
}

func floatingServer(ctx context.Context, cloud string, o floatingOpts, w io.Writer) error {
	c, err := connect(ctx, cloud)
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "project:", projectName(c.provider))
	srv, port, err := floatingTarget(ctx, c, o)
	if err != nil {
		return err
	}
	have, err := collect(ctx, floatingips.List(c.network, floatingips.ListOpts{PortID: port.ID}), floatingips.ExtractFloatingIPs)
	if err != nil {
		return err
	}
	if o.Release {
		return floatingRelease(ctx, c, o, srv, have, w)
	}
	if len(have) > 0 {
		return fmt.Errorf("server %s already has floating IP %s: refusing", srv.Name, have[0].FloatingIP)
	}
	ext, err := externalNetwork(ctx, c, port)
	if err != nil {
		return err
	}
	all, err := collect(ctx, floatingips.List(c.network, floatingips.ListOpts{FloatingNetworkID: ext}), floatingips.ExtractFloatingIPs)
	if err != nil {
		return err
	}
	free := freeFloating(all)
	if len(free) > 0 {
		fmt.Fprintf(w, "plan: reuse floating IP %s id=%s (lowest of %d unassigned on network %s)\n", free[0].FloatingIP, free[0].ID, len(free), ext)
	} else {
		fmt.Fprintf(w, "plan: allocate a floating IP from network %s\n", ext)
	}
	fmt.Fprintf(w, "plan: associate it with server %s id=%s port=%s\n", srv.Name, srv.ID, port.ID)
	if !o.Confirm {
		fmt.Fprintln(w, "dry run: nothing changed; pass --confirm to act")
		return nil
	}
	var fip *floatingips.FloatingIP
	if len(free) > 0 {
		fip, err = floatingips.Update(ctx, c.network, free[0].ID, floatingips.UpdateOpts{PortID: &port.ID}).Extract()
	} else {
		fip, err = floatingips.Create(ctx, c.network, floatingips.CreateOpts{FloatingNetworkID: ext, PortID: port.ID}).Extract()
	}
	if err != nil {
		return fmt.Errorf("floating IP for server %s: %w", srv.Name, err)
	}
	err = waitStatus(ctx, "floating IP "+fip.FloatingIP, o.Timeout, "active", func(ctx context.Context) (string, error) {
		g, err := floatingips.Get(ctx, c.network, fip.ID).Extract()
		if err != nil {
			return "", err
		}
		return strings.ToLower(g.Status), nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "floating IP: %s id=%s server=%s\n", fip.FloatingIP, fip.ID, srv.Name)
	return nil
}

// floatingTarget finds the server by id, checks its name, and returns its one
// port; a server with none or several is refused, there is no guess.
func floatingTarget(ctx context.Context, c *clients, o floatingOpts) (servers.Server, ports.Port, error) {
	ss, err := collect(ctx, servers.List(c.compute, servers.ListOpts{}), servers.ExtractServers)
	if err != nil {
		return servers.Server{}, ports.Port{}, err
	}
	i := slices.IndexFunc(ss, func(s servers.Server) bool { return s.ID == o.ServerID })
	if i < 0 {
		return servers.Server{}, ports.Port{}, fmt.Errorf("no server has id %q", o.ServerID)
	}
	srv := ss[i]
	if srv.Name != o.ServerName {
		return servers.Server{}, ports.Port{}, fmt.Errorf("server %s is named %q, not %q: refusing", o.ServerID, srv.Name, o.ServerName)
	}
	ps, err := collect(ctx, ports.List(c.network, ports.ListOpts{DeviceID: srv.ID}), ports.ExtractPorts)
	if err != nil {
		return servers.Server{}, ports.Port{}, err
	}
	if len(ps) != 1 {
		return servers.Server{}, ports.Port{}, fmt.Errorf("server %s has %d ports, exactly one is required: refusing", srv.Name, len(ps))
	}
	return srv, ps[0], nil
}

// externalNetwork is the one external network of the routers that serve the
// port's subnets; none, or several, is refused.
func externalNetwork(ctx context.Context, c *clients, port ports.Port) (string, error) {
	subnets := map[string]bool{}
	for _, ip := range port.FixedIPs {
		subnets[ip.SubnetID] = true
	}
	nets := map[string]bool{}
	for _, owner := range []string{"network:router_interface", "network:router_interface_distributed"} {
		ifs, err := collect(ctx, ports.List(c.network, ports.ListOpts{DeviceOwner: owner, NetworkID: port.NetworkID}), ports.ExtractPorts)
		if err != nil {
			return "", err
		}
		for _, p := range ifs {
			if !slices.ContainsFunc(p.FixedIPs, func(ip ports.IP) bool { return subnets[ip.SubnetID] }) {
				continue
			}
			r, err := routers.Get(ctx, c.network, p.DeviceID).Extract()
			if err != nil {
				return "", fmt.Errorf("router %s: %w", p.DeviceID, err)
			}
			if r.GatewayInfo.NetworkID != "" {
				nets[r.GatewayInfo.NetworkID] = true
			}
		}
	}
	var ids []string
	for id := range nets {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	switch len(ids) {
	case 1:
		return ids[0], nil
	case 0:
		return "", errors.New("no router with an external gateway serves the server's subnet: cannot tell which network to allocate from")
	}
	return "", fmt.Errorf("the server's subnet reaches several external networks (%s): refusing to pick one", strings.Join(ids, ", "))
}

// freeFloating keeps the unassigned floating IPs, lowest address first.
func freeFloating(all []floatingips.FloatingIP) []floatingips.FloatingIP {
	var free []floatingips.FloatingIP
	for _, f := range all {
		if f.PortID == "" {
			free = append(free, f)
		}
	}
	slices.SortFunc(free, func(a, b floatingips.FloatingIP) int {
		x, _ := netip.ParseAddr(a.FloatingIP)
		y, _ := netip.ParseAddr(b.FloatingIP)
		return x.Compare(y)
	})
	return free
}

func floatingRelease(ctx context.Context, c *clients, o floatingOpts, srv servers.Server, have []floatingips.FloatingIP, w io.Writer) error {
	if len(have) == 0 {
		return fmt.Errorf("server %s has no floating IP: nothing to release", srv.Name)
	}
	for _, f := range have {
		fmt.Fprintf(w, "plan: disassociate floating IP %s id=%s from server %s id=%s\n", f.FloatingIP, f.ID, srv.Name, srv.ID)
		if o.Delete {
			fmt.Fprintf(w, "plan: delete floating IP %s id=%s\n", f.FloatingIP, f.ID)
		}
	}
	if !o.Confirm {
		fmt.Fprintln(w, "dry run: nothing changed; pass --confirm to act")
		return nil
	}
	none := ""
	for _, f := range have {
		if _, err := floatingips.Update(ctx, c.network, f.ID, floatingips.UpdateOpts{PortID: &none}).Extract(); err != nil {
			return fmt.Errorf("disassociate floating IP %s: %w", f.FloatingIP, err)
		}
		fmt.Fprintf(w, "floating IP released: %s id=%s (kept in the project)\n", f.FloatingIP, f.ID)
		if o.Delete {
			if err := floatingips.Delete(ctx, c.network, f.ID).ExtractErr(); err != nil {
				return fmt.Errorf("delete floating IP %s: %w", f.FloatingIP, err)
			}
			fmt.Fprintf(w, "floating IP deleted: %s id=%s\n", f.FloatingIP, f.ID)
		}
	}
	return nil
}
