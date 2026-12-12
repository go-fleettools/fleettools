package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/quotasets"
	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumes"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/volumeattach"
	"github.com/spf13/cobra"
)

// maxAttachGB bounds --size-gb whatever the quota says.
const maxAttachGB = 2000

type volAttachOpts struct {
	ID, Server, Name, Type string
	SizeGB                 int
	Confirm                bool
	Timeout                time.Duration
}

// validate refuses, before any call, what could name another server or volume.
func (o volAttachOpts) validate() error {
	if o.ID == "" || o.Server == "" {
		return errors.New("--id and --server are required: a volume is attached to a server named by its id AND its name")
	}
	if strings.ContainsAny(o.ID+o.Server, "*?[]") {
		return errors.New("--id and --server are exact: no wildcard")
	}
	if err := checkID("--id", o.ID); err != nil {
		return err
	}
	if o.Name == "" {
		return errors.New("--name is required")
	}
	if strings.ContainsAny(o.Name, "*?[]\r\n") {
		return errors.New("--name is exact: no wildcard, no line break")
	}
	if o.SizeGB <= 0 || o.SizeGB > maxAttachGB {
		return fmt.Errorf("--size-gb must be between 1 and %d", maxAttachGB)
	}
	if strings.ContainsAny(o.Type, "\r\n") {
		return errors.New("--type has a line break")
	}
	if o.Timeout <= 0 {
		return errors.New("--timeout must be positive")
	}
	return nil
}

func volumeAttachCmd(cloud *string) *cobra.Command {
	var o volAttachOpts
	c := &cobra.Command{
		Use:   "volume-attach",
		Short: "create an empty Cinder volume and attach it to one ACTIVE server (id AND name); dry run unless --confirm; waits for in-use and prints the device",
		Long: "Creates an empty volume (--size-gb, at most " + fmt.Sprint(maxAttachGB) + "; --type optional) named --name and attaches it to the\n" +
			"server named by --id AND --server. Without --confirm it prints exactly what would be created and attached\n" +
			"and sends nothing (it still reads the server, the volume names and the quota).\n\n" +
			"Refused: a server that is not ACTIVE, an id/name mismatch, a size above the free volume quota (gigabytes\n" +
			"and volumes). Idempotent by --name: a volume of that name that exists is printed (with its device when it\n" +
			"is already attached to this server) and nothing is created or attached; several of the name are refused.\n" +
			"Run it once per server with distinct --name values.\n\n" +
			"Cinder create a volume: https://docs.openstack.org/api-ref/block-storage/v3/#create-a-volume\n" +
			"Nova attach a volume: https://docs.openstack.org/api-ref/compute/#attach-a-volume-to-an-instance",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			if err := o.validate(); err != nil {
				return err
			}
			return volumeAttach(cmd.Context(), *cloud, o, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	f := c.Flags()
	f.StringVar(&o.ID, "id", "", "server id (exact, required)")
	f.StringVar(&o.Server, "server", "", "server name (exact, required, must match the id's server)")
	f.StringVar(&o.Name, "name", "", "volume name (required; distinct per server)")
	f.IntVar(&o.SizeGB, "size-gb", 0, "volume size in GiB (1 to "+fmt.Sprint(maxAttachGB)+")")
	f.StringVar(&o.Type, "type", "", "Cinder volume type (optional; the project default when empty)")
	f.BoolVar(&o.Confirm, "confirm", false, "act; without it the plan is printed and nothing is sent")
	f.DurationVar(&o.Timeout, "timeout", 10*time.Minute, "bound of each wait (available, then in-use); the volume is kept on timeout")
	return c
}

// quotaRoom refuses a size the project's volume quota cannot hold; -1 is
// unlimited.
func quotaRoom(u quotasets.QuotaUsageSet, size int) error {
	if l := u.Gigabytes.Limit; l >= 0 {
		if free := l - u.Gigabytes.InUse - u.Gigabytes.Reserved; size > free {
			return fmt.Errorf("--size-gb %d exceeds the free volume quota: %d GB free (limit %d, in use %d, reserved %d)", size, free, l, u.Gigabytes.InUse, u.Gigabytes.Reserved)
		}
	}
	if l := u.Volumes.Limit; l >= 0 && u.Volumes.InUse+u.Volumes.Reserved+1 > l {
		return fmt.Errorf("the volume quota is full: %d of %d volumes in use or reserved", u.Volumes.InUse+u.Volumes.Reserved, l)
	}
	return nil
}

// deviceOf reads the device Nova reports for volume vol on the server.
func deviceOf(ctx context.Context, c *clients, srv, vol string) (string, error) {
	as, err := collect(ctx, volumeattach.List(c.compute, srv), volumeattach.ExtractVolumeAttachments)
	if err != nil {
		return "", fmt.Errorf("list the volume attachments of server %s: %w", srv, err)
	}
	for _, a := range as {
		if a.VolumeID == vol {
			return a.Device, nil
		}
	}
	return "", fmt.Errorf("Nova lists no attachment of volume %s on server %s", vol, srv)
}

func volumeAttach(ctx context.Context, cloud string, o volAttachOpts, w, ew io.Writer) error {
	c, err := connectBounded(ctx, cloud)
	if err != nil {
		return err
	}
	srv, err := servers.Get(ctx, c.compute, o.ID).Extract()
	if err != nil {
		return fmt.Errorf("server %s: %w", o.ID, err)
	}
	if srv.ID != o.ID {
		return fmt.Errorf("server %s: the answer is for server %q", o.ID, srv.ID)
	}
	if srv.Name != o.Server {
		return fmt.Errorf("server %s is named %q, not %q: refusing", o.ID, srv.Name, o.Server)
	}
	if srv.Status != "ACTIVE" {
		return fmt.Errorf("server %s is %s: a volume is attached to an ACTIVE server only", srv.Name, srv.Status)
	}
	v, err := findVolume(ctx, c, o.Name)
	if err != nil {
		return err
	}
	if v != nil {
		fmt.Fprintf(w, "volume %q already exists: id=%s size=%dGiB status=%s; not creating another\n", o.Name, v.ID, v.Size, v.Status)
		for _, a := range v.Attachments {
			if a.ServerID == srv.ID {
				fmt.Fprintf(w, "already attached to server %s id=%s device=%s\n", srv.Name, srv.ID, a.Device)
			} else {
				fmt.Fprintf(w, "attached to another server: id=%s device=%s\n", a.ServerID, a.Device)
			}
		}
		return nil
	}
	q, err := quotasets.GetUsage(ctx, c.volume, projectID(c.provider)).Extract()
	if err != nil {
		return fmt.Errorf("volume quota: %w", err)
	}
	if err := quotaRoom(q, o.SizeGB); err != nil {
		return err
	}
	typ := o.Type
	if typ == "" {
		typ = "(project default)"
	}
	fmt.Fprintf(w, "plan: create empty volume %q size=%dGiB type=%s, then attach it to server %s id=%s status=%s\n", o.Name, o.SizeGB, typ, srv.Name, srv.ID, srv.Status)
	if !o.Confirm {
		fmt.Fprintln(w, "dry run: nothing sent; pass --confirm to act")
		return nil
	}
	nv, err := volumes.Create(ctx, c.volume, volumes.CreateOpts{Size: o.SizeGB, Name: o.Name, VolumeType: o.Type}, nil).Extract()
	if err != nil {
		return fmt.Errorf("create volume %q: %w", o.Name, err)
	}
	fmt.Fprintf(w, "volume created: id=%s name=%q size=%dGiB\n", nv.ID, o.Name, o.SizeGB)
	if _, err := findVolume(ctx, c, o.Name); err != nil {
		fmt.Fprintf(ew, "volume-attach: created volume %s; duplicate check failed: %v\n", nv.ID, err)
		return fmt.Errorf("created volume %s: %w", nv.ID, err)
	}
	status := func(ctx context.Context) (string, error) {
		g, err := volumes.Get(ctx, c.volume, nv.ID).Extract()
		if err != nil {
			return "", err
		}
		return g.Status, nil
	}
	kept := func(err error) error {
		fmt.Fprintf(ew, "volume-attach incomplete: volume %s is kept; nothing was deleted\n", nv.ID)
		return err
	}
	if err := waitStatus(ctx, "volume "+nv.ID, o.Timeout, "available", status); err != nil {
		return kept(err)
	}
	if _, err := volumeattach.Create(ctx, c.compute, srv.ID, volumeattach.CreateOpts{VolumeID: nv.ID}).Extract(); err != nil {
		return kept(fmt.Errorf("attach volume %s to server %s: %w", nv.ID, srv.Name, err))
	}
	if err := waitStatus(ctx, "volume "+nv.ID, o.Timeout, "in-use", status); err != nil {
		return kept(err)
	}
	dev, err := deviceOf(ctx, c, srv.ID, nv.ID)
	if err != nil {
		return kept(err)
	}
	fmt.Fprintf(w, "attached: volume=%s name=%q size=%dGiB server=%s id=%s device=%s\n", nv.ID, o.Name, o.SizeGB, srv.Name, srv.ID, dev)
	return nil
}
