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

// extendMicroversion is the first Cinder microversion that extends a volume
// while it is attached (Block Storage v3 microversion history, 3.42).
const extendMicroversion = "3.42"

// volumeExtendCmd is `osvm volume extend ID --size N`.
func volumeExtendCmd(cloud *string) *cobra.Command {
	var size int
	var confirm bool
	var timeout time.Duration
	c := &cobra.Command{
		Use:   "extend ID",
		Short: "grow one Cinder volume to --size GiB, attached or not (dry run unless --confirm)",
		Long: "Grows the volume ID to --size GiB (the new total, at most " + fmt.Sprint(maxAttachGB) + ") and waits until Cinder reports that size in the\n" +
			"status the volume had before. An attached (in-use) volume is extended online, at Cinder microversion " + extendMicroversion + ".\n" +
			"Without --confirm it prints the plan and sends nothing.\n\n" +
			"Refused: a size smaller than the current one (Cinder cannot shrink), a status other than available or in-use,\n" +
			"a growth above the free gigabytes quota. A volume that already has the size is left alone, exit 0.\n\n" +
			"The filesystem is NOT grown: do it in the guest afterwards (ext4: resize2fs DEVICE).\n\n" +
			"Cinder extend a volume: https://docs.openstack.org/api-ref/block-storage/v3/#extend-a-volume-s-size",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			if err := checkID("volume", args[0]); err != nil {
				return err
			}
			if size <= 0 || size > maxAttachGB {
				return fmt.Errorf("--size must be between 1 and %d", maxAttachGB)
			}
			if timeout <= 0 {
				return errors.New("--timeout must be positive")
			}
			if err := volumeExtend(cmd.Context(), *cloud, args[0], size, confirm, timeout, cmd.OutOrStdout()); err != nil {
				return errors.New(capText(cleanText(err.Error())))
			}
			return nil
		},
	}
	f := c.Flags()
	f.IntVar(&size, "size", 0, "new total size in GiB (required)")
	f.BoolVar(&confirm, "confirm", false, "act; without it the plan is printed and nothing is sent")
	f.DurationVar(&timeout, "timeout", 10*time.Minute, "bound of each request and of the wait for the new size")
	return c
}

// readVolume reads one volume and refuses an answer about another one.
func readVolume(ctx context.Context, c *clients, id string) (*volumes.Volume, error) {
	v, err := volumes.Get(ctx, c.volume, id).Extract()
	if err != nil {
		return nil, fmt.Errorf("volume %s: %w", id, err)
	}
	if v.ID != id {
		return nil, fmt.Errorf("volume %s: the answer is for volume %q", id, v.ID)
	}
	return v, nil
}

// sent marks a failure of the wait: the request was accepted and is not undone.
func sent(err error) error {
	return fmt.Errorf("%w (the request was accepted and may still complete: read the volume again)", err)
}

// growRoom refuses a growth the free gigabytes quota cannot hold; -1 is unlimited.
func growRoom(u quotasets.QuotaUsageSet, delta int) error {
	const sane = 1 << 40
	g := u.Gigabytes
	if g.InUse < 0 || g.Reserved < 0 || g.Limit < -1 || g.InUse > sane || g.Reserved > sane || g.Limit > sane {
		return fmt.Errorf("the gigabytes quota answer cannot be true (in use %d, reserved %d, limit %d): refusing", g.InUse, g.Reserved, g.Limit)
	}
	if g.Limit >= 0 {
		if free := g.Limit - g.InUse - g.Reserved; delta > free {
			return fmt.Errorf("growing by %d GB exceeds the free volume quota: %d GB free (limit %d, in use %d, reserved %d)", delta, free, g.Limit, g.InUse, g.Reserved)
		}
	}
	return nil
}

func volumeExtend(ctx context.Context, cloud, id string, size int, confirm bool, timeout time.Duration, w io.Writer) error {
	c, err := connectBoundedTimeout(ctx, cloud, timeout)
	if err != nil {
		return err
	}
	v, err := readVolume(ctx, c, id)
	if err != nil {
		return err
	}
	was, status := v.Size, v.Status
	if status != "available" && status != "in-use" {
		return fmt.Errorf("volume %s is %s: only an available or in-use volume is extended", id, q(status))
	}
	if size < was {
		return fmt.Errorf("volume %s is %d GiB and --size is %d: Cinder cannot shrink a volume", id, was, size)
	}
	if size == was {
		fmt.Fprintf(w, "volume %s name=%q is already %dGiB: nothing to do\n", id, v.Name, was)
		return nil
	}
	qu, err := quotasets.GetUsage(ctx, c.volume, projectID(c.provider)).Extract()
	if err != nil {
		return fmt.Errorf("volume quota: %w", err)
	}
	if err := growRoom(qu, size-was); err != nil {
		return err
	}
	on := []string{}
	for _, a := range v.Attachments {
		on = append(on, "server="+q(a.ServerID)+" device="+q(a.Device))
	}
	fmt.Fprintf(w, "plan: extend volume %s name=%q from %dGiB to %dGiB status=%s %s\n", id, v.Name, was, size, status, strings.Join(on, " "))
	if !confirm {
		fmt.Fprintln(w, "dry run: nothing sent; pass --confirm to act")
		return nil
	}
	cc := *c.volume
	if status == "in-use" {
		cc.Microversion = extendMicroversion
	}
	if err := volumes.ExtendSize(ctx, &cc, id, volumes.ExtendSizeOpts{NewSize: size}).ExtractErr(); err != nil {
		return fmt.Errorf("extend volume %s: %w", id, err)
	}
	// the size changes when the backend is done; until then the status is
	// "extending", or still the old one with the old size
	err = waitStatus(ctx, "volume "+id, timeout, "done", func(ctx context.Context) (string, error) {
		g, err := readVolume(ctx, c, id)
		if err != nil {
			return "", err
		}
		if g.Size == size && g.Status == status {
			return "done", nil
		}
		if strings.HasPrefix(g.Status, "error") {
			return g.Status, nil
		}
		return fmt.Sprintf("%s at %dGiB", g.Status, g.Size), nil
	})
	if err != nil {
		return sent(err)
	}
	fmt.Fprintf(w, "extended: volume=%s name=%q size=%dGiB (was %dGiB) as Cinder reports it; check the device size in the guest, then grow the filesystem\n", id, v.Name, size, was)
	return nil
}

// volumeDetachCmd is `osvm volume detach --id ID --name NAME --server NAME`.
func volumeDetachCmd(cloud *string) *cobra.Command {
	var id, name, server string
	var confirm bool
	var timeout time.Duration
	c := &cobra.Command{
		Use:   "detach",
		Short: "detach one data volume, named by id AND name, from its server (dry run unless --confirm)",
		Long: "Detaches the volume named by --id AND its exact --name from the server --server (its exact name), and waits until it is\n" +
			"available. The volume and its data are kept (volume delete removes it). Without --confirm it prints the volume\n" +
			"and the server and sends nothing.\n\n" +
			"UNMOUNT the filesystem in the guest first: osvm cannot see the guest, and a mounted volume pulled away can\n" +
			"lose data.\n\n" +
			"Refused: a volume or server name that does not match, a volume not marked as not bootable, a volume with several attachments or in a status\n" +
			"other than in-use. A volume already available with no attachment is left alone, exit 0.\n\n" +
			"Nova detach a volume: https://docs.openstack.org/api-ref/compute/#detach-a-volume-from-an-instance",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			if id == "" || name == "" || server == "" {
				return errors.New("--id, --name and --server are required: a volume is detached by its id, its name AND its server")
			}
			if err := checkID("volume", id); err != nil {
				return err
			}
			if timeout <= 0 {
				return errors.New("--timeout must be positive")
			}
			if err := volumeDetach(cmd.Context(), *cloud, id, name, server, confirm, timeout, cmd.OutOrStdout()); err != nil {
				return errors.New(capText(cleanText(err.Error())))
			}
			return nil
		},
	}
	f := c.Flags()
	f.StringVar(&id, "id", "", "volume id (exact, required)")
	f.StringVar(&name, "name", "", "volume name (exact, required, must match the id's volume)")
	f.StringVar(&server, "server", "", "name of the server that has the volume (exact, required)")
	f.BoolVar(&confirm, "confirm", false, "act; without it the plan is printed and nothing is sent")
	f.DurationVar(&timeout, "timeout", 10*time.Minute, "bound of each request and of the wait for the volume to be available")
	return c
}

func volumeDetach(ctx context.Context, cloud, id, name, server string, confirm bool, timeout time.Duration, w io.Writer) error {
	c, err := connectBoundedTimeout(ctx, cloud, timeout)
	if err != nil {
		return err
	}
	v, err := readVolume(ctx, c, id)
	if err != nil {
		return err
	}
	if v.Name != name {
		return fmt.Errorf("volume %s is named %q, not %q: refusing", id, v.Name, name)
	}
	if v.Status == "available" && len(v.Attachments) == 0 {
		fmt.Fprintf(w, "volume %s name=%q is not attached: nothing to do\n", id, v.Name)
		return nil
	}
	if v.Status != "in-use" || len(v.Attachments) != 1 {
		return fmt.Errorf("volume %s is %s with %d attachments: only an in-use volume with one attachment is detached", id, q(v.Status), len(v.Attachments))
	}
	if v.Bootable != "false" {
		return fmt.Errorf("volume %s has bootable=%s: refusing to detach what may be a system disk", id, q(v.Bootable))
	}
	a := v.Attachments[0]
	if err := checkID("the server id of the attachment", a.ServerID); err != nil {
		return err
	}
	srv, err := servers.Get(ctx, c.compute, a.ServerID).Extract()
	if err != nil {
		return fmt.Errorf("server %s: %w", a.ServerID, err)
	}
	if srv.ID != a.ServerID {
		return fmt.Errorf("server %s: the answer is for server %q", a.ServerID, srv.ID)
	}
	if srv.Name != server {
		return fmt.Errorf("volume %s is on the server named %q, not %q: refusing", id, srv.Name, server)
	}
	fmt.Fprintf(w, "plan: detach volume %s name=%q size=%dGiB device=%s from server %s id=%s\n", id, v.Name, v.Size, q(a.Device), q(srv.Name), a.ServerID)
	if !confirm {
		fmt.Fprintln(w, "dry run: nothing sent; pass --confirm to act")
		return nil
	}
	if err := volumeattach.Delete(ctx, c.compute, a.ServerID, id).ExtractErr(); err != nil {
		return fmt.Errorf("detach volume %s from server %s: %w", id, q(srv.Name), err)
	}
	err = waitStatus(ctx, "volume "+id, timeout, "detached", func(ctx context.Context) (string, error) {
		g, err := readVolume(ctx, c, id)
		if err != nil {
			return "", err
		}
		if g.Status == "available" && len(g.Attachments) == 0 {
			return "detached", nil
		}
		return g.Status, nil
	})
	if err != nil {
		return sent(err)
	}
	fmt.Fprintf(w, "detached: volume=%s name=%q from server %s id=%s; the volume is kept\n", id, v.Name, q(srv.Name), a.ServerID)
	return nil
}
