package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/gophercloud/gophercloud/v2"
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
// reboot; --delete only goes with the release verb.
func (o floatingOpts) validate() error {
	if o.ServerID == "" || o.ServerName == "" {
		return errors.New("--server-id and --server-name are required: a server is named by its id AND its name")
	}
	if strings.ContainsAny(o.ServerID+o.ServerName, "*?[]") {
		return errors.New("--server-id and --server-name are exact: no wildcard")
	}
	if o.Delete && !o.Release {
		return errors.New("--delete only goes with release")
	}
	if o.Timeout <= 0 {
		return errors.New("--timeout must be positive")
	}
	return nil
}

// floatingGroupCmd is `osvm floating <verb>`: assign gives a server a floating
// IP, release takes it back.
func floatingGroupCmd(cloud *string) *cobra.Command {
	return resourceGroup("floating", "floating IPs: assign, release",
		floatingVerbCmd(cloud, false), floatingVerbCmd(cloud, true))
}

func floatingVerbCmd(cloud *string, release bool) *cobra.Command {
	var o floatingOpts
	short, long := "give one private-network server a floating IP (dry run unless --confirm)", `floating assign gives ONE server a floating IP, to point DNS A records at it.

The server is named by --server-id AND --server-name, both exact, and must have
exactly one port and no floating IP yet. An UNASSIGNED floating IP of the
project on the external network of the router that serves the port's subnet is
reused first (the lowest address when several are free, and the plan says
which); otherwise one is allocated from that network. A server whose subnet has
no router, or routers to several external networks, is refused.

Without --confirm the plan is printed and nothing changes. With --confirm the
address is printed once the floating IP is ACTIVE (bounded by --timeout).

`+"`floating release`"+` is the way back.`
	if release {
		short = "take the floating IP(s) off one server (dry run unless --confirm); --delete also deletes the address"
		long = `floating release disassociates the floating IP(s) of ONE server (dry run too).
The address itself is kept in the project for reuse unless --delete is given.

The server is named by --server-id AND --server-name, both exact. Without
--confirm the plan is printed and nothing changes.`
	}
	c := &cobra.Command{
		Use:   "assign",
		Short: short,
		Long:  long,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			o.Release = release
			if err := o.validate(); err != nil {
				return err
			}
			return floatingServer(cmd.Context(), *cloud, o, cmd.OutOrStdout())
		},
	}
	if release {
		c.Use = "release"
	}
	f := c.Flags()
	f.StringVar(&o.ServerID, "server-id", "", "server id (exact, required)")
	f.StringVar(&o.ServerName, "server-name", "", "server name (exact, required, must match the id's server)")
	if release {
		f.BoolVar(&o.Delete, "delete", false, "also delete the floating IP (default: keep it for reuse)")
	}
	f.BoolVar(&o.Confirm, "confirm", false, "act; without it the plan is printed and nothing changes")
	f.DurationVar(&o.Timeout, "timeout", 5*time.Minute, "bound of the wait for the floating IP to be ACTIVE")
	return c
}

func floatingServer(ctx context.Context, cloud string, o floatingOpts, w io.Writer) error {
	c, err := floatingConnect(ctx, cloud)
	if err != nil {
		return err
	}
	pid := projectID(c.provider)
	if pid == "" {
		return errors.New("the token names no project: cannot tell which floating IPs are ours")
	}
	fmt.Fprintln(w, "project:", cleanText(projectName(c.provider)))
	srv, port, err := floatingTarget(ctx, c, o)
	if err != nil {
		return err
	}
	have, err := collectCapped(ctx, floatingips.List(c.network, floatingips.ListOpts{PortID: port.ID}), floatingips.ExtractFloatingIPs)
	if err != nil {
		return err
	}
	if o.Release {
		return floatingRelease(ctx, c, o, srv, port, pid, have, w)
	}
	if len(have) > 0 {
		return fmt.Errorf("server %s already has floating IP %s: refusing", cleanText(srv.Name), cleanText(have[0].FloatingIP))
	}
	ext, err := externalNetwork(ctx, c, port)
	if err != nil {
		return err
	}
	all, err := collectCapped(ctx, floatingips.List(c.network, floatingips.ListOpts{FloatingNetworkID: ext, ProjectID: pid}), floatingips.ExtractFloatingIPs)
	if err != nil {
		return err
	}
	free, err := freeFloating(all, pid)
	if err != nil {
		return err
	}
	if len(free) > 0 {
		fmt.Fprintf(w, "plan: reuse floating IP %s id=%s (lowest of %d unassigned on network %s)\n", cleanText(free[0].FloatingIP), cleanText(free[0].ID), len(free), cleanText(ext))
	} else {
		fmt.Fprintf(w, "plan: allocate a floating IP from network %s\n", cleanText(ext))
	}
	fmt.Fprintf(w, "plan: associate it with server %s id=%s port=%s\n", cleanText(srv.Name), cleanText(srv.ID), cleanText(port.ID))
	if !o.Confirm {
		fmt.Fprintln(w, "dry run: nothing changed; pass --confirm to act")
		return nil
	}
	var fip *floatingips.FloatingIP
	if len(free) > 0 {
		fip, err = floatingReuse(ctx, c, free[0].ID, pid, port.ID)
	} else {
		fip, err = floatingips.Create(ctx, c.network, floatingips.CreateOpts{FloatingNetworkID: ext, PortID: port.ID}).Extract()
	}
	if err != nil {
		return fmt.Errorf("floating IP for server %s: %w", cleanText(srv.Name), err)
	}
	if fip.PortID != port.ID {
		return fmt.Errorf("floating IP %s id=%s is associated with port %q, not %s: refusing to report success; check that address, it is still allocated", cleanText(fip.FloatingIP), cleanText(fip.ID), cleanText(fip.PortID), cleanText(port.ID))
	}
	err = waitStatus(ctx, "floating IP "+cleanText(fip.FloatingIP), o.Timeout, "active", func(ctx context.Context) (string, error) {
		g, err := floatingips.Get(ctx, c.network, fip.ID).Extract()
		if err != nil {
			return "", err
		}
		if g.PortID != port.ID {
			return "", &portMoved{got: g.PortID, want: port.ID}
		}
		return strings.ToLower(g.Status), nil
	})
	if err != nil {
		return fmt.Errorf("floating IP id=%s was left as it is, check it: %w", cleanText(fip.ID), err)
	}
	fmt.Fprintf(w, "floating IP: %s id=%s server=%s\n", cleanText(fip.FloatingIP), cleanText(fip.ID), cleanText(srv.Name))
	return nil
}

// floatingConnect is connect with every answer bounded and a per-request
// timeout (the volume verbs' client), without their block-storage requirement.
func floatingConnect(ctx context.Context, cloud string) (*clients, error) {
	return connectWith(ctx, cloud, &http.Client{Transport: boundedTransport{http.DefaultTransport}, Timeout: requestTimeout})
}

// floatingReuse associates the floating IP id with the port. The plan was read
// earlier, so it is read again now: an address that is no longer ours and free
// is refused, and the update carries the revision just read (If-Match, answered
// 412 when someone changed it since), so two runs cannot both take it.
func floatingReuse(ctx context.Context, c *clients, id, pid, portID string) (*floatingips.FloatingIP, error) {
	g, err := floatingReread(ctx, c, id, pid)
	if err != nil {
		return nil, err
	}
	if g.PortID != "" {
		return nil, fmt.Errorf("floating IP %s was associated with port %s meanwhile: refusing to move it", cleanText(g.FloatingIP), cleanText(g.PortID))
	}
	return floatingips.Update(ctx, c.network, id, floatingips.UpdateOpts{PortID: &portID, RevisionNumber: &g.RevisionNumber}).Extract()
}

// floatingTarget finds the server by id, checks its name, and returns its one
// port; a server with none or several is refused, there is no guess.
func floatingTarget(ctx context.Context, c *clients, o floatingOpts) (servers.Server, ports.Port, error) {
	ss, err := collectCapped(ctx, servers.List(c.compute, servers.ListOpts{}), servers.ExtractServers)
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
	ps, err := collectCapped(ctx, ports.List(c.network, ports.ListOpts{DeviceID: srv.ID}), ports.ExtractPorts)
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
	for _, owner := range []string{"network:router_interface", "network:router_interface_distributed", "network:ha_router_replicated_interface"} {
		ifs, err := collectCapped(ctx, ports.List(c.network, ports.ListOpts{DeviceOwner: owner, NetworkID: port.NetworkID}), ports.ExtractPorts)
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

// freeFloating keeps the project pid's unassigned floating IPs, lowest address
// first. An address that does not parse is refused, never sorted as zero.
func freeFloating(all []floatingips.FloatingIP, pid string) ([]floatingips.FloatingIP, error) {
	var free []floatingips.FloatingIP
	addr := map[string]netip.Addr{}
	for _, f := range all {
		if f.PortID != "" || f.ProjectID != pid {
			continue
		}
		a, err := netip.ParseAddr(f.FloatingIP)
		if err != nil {
			return nil, fmt.Errorf("floating IP id=%s has the address %q, which is not an IP address: refusing", cleanText(f.ID), cleanText(f.FloatingIP))
		}
		addr[f.ID] = a
		free = append(free, f)
	}
	slices.SortFunc(free, func(a, b floatingips.FloatingIP) int { return addr[a.ID].Compare(addr[b.ID]) })
	return free, nil
}

// portMoved says the address is on another port than the one asked: a final
// answer, never a failed look to retry.
type portMoved struct{ got, want string }

func (e *portMoved) Error() string {
	return fmt.Sprintf("associated with port %q, not %s", cleanText(e.got), cleanText(e.want))
}

// floatingReread reads the floating IP id again and refuses one that is not the
// project pid's: the plan was made from a listing, the act is made on this read.
func floatingReread(ctx context.Context, c *clients, id, pid string) (*floatingips.FloatingIP, error) {
	g, err := floatingips.Get(ctx, c.network, id).Extract()
	if err != nil {
		return nil, fmt.Errorf("read floating IP id=%s: %w", cleanText(id), err)
	}
	if g.ProjectID != pid {
		return nil, fmt.Errorf("floating IP %s belongs to project %q: refusing", cleanText(g.FloatingIP), cleanText(g.ProjectID))
	}
	return g, nil
}

// floatingDelete deletes the floating IP id only if it is still at the
// revision just read (If-Match, answered 412 otherwise). gophercloud's Delete
// takes no headers, so the request is made through the service client.
func floatingDelete(ctx context.Context, c *clients, id string, revision int) error {
	resp, err := c.network.Delete(ctx, c.network.ServiceURL("floatingips", id), &gophercloud.RequestOpts{
		MoreHeaders: map[string]string{"If-Match": fmt.Sprintf("revision_number=%d", revision)},
	})
	_, _, err = gophercloud.ParseResponse(resp, err)
	return err
}

func floatingRelease(ctx context.Context, c *clients, o floatingOpts, srv servers.Server, port ports.Port, pid string, have []floatingips.FloatingIP, w io.Writer) error {
	if len(have) == 0 {
		return fmt.Errorf("server %s has no floating IP: nothing to release", cleanText(srv.Name))
	}
	for _, f := range have {
		fmt.Fprintf(w, "plan: disassociate floating IP %s id=%s from server %s id=%s\n", cleanText(f.FloatingIP), cleanText(f.ID), cleanText(srv.Name), cleanText(srv.ID))
		if o.Delete {
			fmt.Fprintf(w, "plan: delete floating IP %s id=%s\n", cleanText(f.FloatingIP), cleanText(f.ID))
		}
	}
	if !o.Confirm {
		fmt.Fprintln(w, "dry run: nothing changed; pass --confirm to act")
		return nil
	}
	none := ""
	for _, f := range have {
		g, err := floatingReread(ctx, c, f.ID, pid)
		if err != nil {
			return err
		}
		if g.PortID != port.ID {
			return fmt.Errorf("floating IP %s is now associated with port %q, not the server's %s: refusing to release it", cleanText(g.FloatingIP), cleanText(g.PortID), cleanText(port.ID))
		}
		if _, err := floatingips.Update(ctx, c.network, f.ID, floatingips.UpdateOpts{PortID: &none, RevisionNumber: &g.RevisionNumber}).Extract(); err != nil {
			return fmt.Errorf("disassociate floating IP %s: %w", f.FloatingIP, err)
		}
		fmt.Fprintf(w, "floating IP released: %s id=%s (kept in the project)\n", cleanText(f.FloatingIP), cleanText(f.ID))
		if o.Delete {
			d, err := floatingReread(ctx, c, f.ID, pid)
			if err != nil {
				return err
			}
			if d.PortID != "" {
				return fmt.Errorf("floating IP %s was associated with port %q meanwhile: refusing to delete it", cleanText(d.FloatingIP), cleanText(d.PortID))
			}
			if err := floatingDelete(ctx, c, f.ID, d.RevisionNumber); err != nil {
				return fmt.Errorf("delete floating IP %s: %w", f.FloatingIP, err)
			}
			fmt.Fprintf(w, "floating IP deleted: %s id=%s\n", cleanText(f.FloatingIP), cleanText(f.ID))
		}
	}
	return nil
}
