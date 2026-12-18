package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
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

// volumeCreateCmd is `osvm volume create`, two modes told apart by --image:
// with --image it creates a volume from that image and waits until it is
// available; without it, it creates an empty volume and attaches it to the
// server named by --id AND --server.
func volumeCreateCmd(cloud *string) *cobra.Command {
	var o volAttachOpts
	var image string
	c := &cobra.Command{
		Use:   "create",
		Short: "create a Cinder volume: from an image (--image), or empty and attached to one ACTIVE server (--id AND --server, dry run unless --confirm)",
		Long: "Two modes.\n\n" +
			"FROM AN IMAGE: --image IMAGE_ID --name NAME --size-gb N [--timeout D, default 30m]: creates a volume from the image\n" +
			"and waits until it is available (prints the elapsed time); the volume is kept on timeout. Not combined with\n" +
			"--id, --server, --type or --confirm.\n\n" +
			concurrencyNote("volume") + "\n\n" +
			"EMPTY AND ATTACHED (no --image; was volume-attach, --timeout default 10m): " + "Creates an empty volume (--size-gb, at most " + fmt.Sprint(maxAttachGB) + "; --type optional) named --name and attaches it to the\n" +
			"server named by --id AND --server. Without --confirm it prints exactly what would be created and attached\n" +
			"and sends nothing (it still reads the server, the volume names and the quota).\n\n" +
			"Refused: a server that is not ACTIVE, an id/name mismatch, a size above the free volume quota (gigabytes\n" +
			"and volumes). Idempotent by --name: a volume of that name that exists is judged. Attached to this server with the\n" +
			"right size: printed with its device, exit 0. Available with no attachment (the state kept after a failed\n" +
			"run), the right size, and metadata " + attachMarkerKey + " naming this server (written when this command created it):\n" +
			"the attach is finished. An available volume without that mark is never reused, because Cinder cannot tell a\n" +
			"volume never used from one used and detached: it is refused and kept. Anything else (another server, another\n" +
			"size, creating, error) and several of the name are refused. --timeout bounds every request and each wait.\n" +
			"Run it once per server with distinct --name values.\n\n" +
			"Cinder create a volume: https://docs.openstack.org/api-ref/block-storage/v3/#create-a-volume\n" +
			"Nova attach a volume: https://docs.openstack.org/api-ref/compute/#attach-a-volume-to-an-instance",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			timeoutSet := cmd.Flags().Changed("timeout")
			if image != "" {
				if o.ID != "" || o.Server != "" || o.Type != "" || o.Confirm {
					return errors.New("--image cannot be combined with --id, --server, --type or --confirm")
				}
				if o.Name == "" || o.SizeGB <= 0 {
					return errors.New("--image, --name and a positive --size-gb are required")
				}
				if !timeoutSet {
					o.Timeout = 30 * time.Minute
				}
				if o.Timeout <= 0 {
					return errors.New("--timeout must be positive")
				}
				return volumeFromImageCLI(cmd.Context(), *cloud, image, o.Name, o.SizeGB, o.Timeout, cmd.OutOrStdout(), cmd.ErrOrStderr())
			}
			if err := o.validate(); err != nil {
				return err
			}
			// errors carry no control character of an API answer: they end on the terminal
			if err := volumeAttach(cmd.Context(), *cloud, o, cmd.OutOrStdout(), cmd.ErrOrStderr()); err != nil {
				return errors.New(capText(cleanText(err.Error())))
			}
			return nil
		},
	}
	f := c.Flags()
	f.StringVar(&image, "image", "", "image id (imageRef): create the volume from this image instead of attaching an empty one")
	f.StringVar(&o.ID, "id", "", "server id (exact, required)")
	f.StringVar(&o.Server, "server", "", "server name (exact, required, must match the id's server)")
	f.StringVar(&o.Name, "name", "", "volume name (required; distinct per server)")
	f.IntVar(&o.SizeGB, "size-gb", 0, "volume size in GiB (1 to "+fmt.Sprint(maxAttachGB)+")")
	f.StringVar(&o.Type, "type", "", "Cinder volume type (optional; the project default when empty)")
	f.BoolVar(&o.Confirm, "confirm", false, "act; without it the plan is printed and nothing is sent")
	f.DurationVar(&o.Timeout, "timeout", 10*time.Minute, "bound of each wait; default 10m for the attach mode (available, then in-use), 30m with --image (available); the volume is kept on timeout")
	return c
}

// quotaRoom refuses a size the project's volume quota cannot hold; -1 is
// unlimited.
func quotaRoom(u quotasets.QuotaUsageSet, size int) error {
	// in use + reserved must not wrap: 1<<40 each is already far past any quota
	const sane = 1 << 40
	for name, q := range map[string]quotasets.QuotaUsage{"gigabytes": u.Gigabytes, "volumes": u.Volumes} {
		if q.InUse < 0 || q.Reserved < 0 || q.Limit < -1 || q.InUse > sane || q.Reserved > sane || q.Limit > sane {
			return fmt.Errorf("the %s quota answer cannot be true (in use %d, reserved %d, limit %d): refusing", name, q.InUse, q.Reserved, q.Limit)
		}
	}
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

var deviceRE = regexp.MustCompile(`^/dev/[A-Za-z0-9_./-]{1,64}$`)

// checkDevice refuses a device that is not a path under /dev: it is printed on
// a line a caller parses.
func checkDevice(vol, dev string) (string, error) {
	if !deviceRE.MatchString(dev) {
		return "", fmt.Errorf("the device %q of volume %s is not a device path: refusing to print it", dev, vol)
	}
	return dev, nil
}

// deviceOf reads the device Nova reports for volume vol on the server.
func deviceOf(ctx context.Context, c *clients, srv, vol string) (string, error) {
	as, err := collect(ctx, volumeattach.List(c.compute, srv), volumeattach.ExtractVolumeAttachments)
	if err != nil {
		return "", fmt.Errorf("list the volume attachments of server %s: %w", srv, err)
	}
	for _, a := range as {
		if a.VolumeID == vol {
			return checkDevice(vol, a.Device)
		}
	}
	return "", fmt.Errorf("Nova lists no attachment of volume %s on server %s", vol, srv)
}

func volumeAttach(ctx context.Context, cloud string, o volAttachOpts, w, ew io.Writer) error {
	// --timeout bounds every request, the sign-in included.
	c, err := connectBoundedTimeout(ctx, cloud, o.Timeout)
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
		return existingVolume(ctx, c, srv, v, o, w, ew)
	}
	qu, err := quotasets.GetUsage(ctx, c.volume, projectID(c.provider)).Extract()
	if err != nil {
		return fmt.Errorf("volume quota: %w", err)
	}
	if err := quotaRoom(qu, o.SizeGB); err != nil {
		return err
	}
	typ := o.Type
	if typ == "" {
		typ = "(project default)"
	}
	fmt.Fprintf(w, "plan: create empty volume %q size=%dGiB type=%s, then attach it to server %s id=%s status=%s\n", o.Name, o.SizeGB, typ, q(srv.Name), srv.ID, srv.Status)
	if !o.Confirm {
		fmt.Fprintln(w, "dry run: nothing sent; pass --confirm to act")
		return nil
	}
	nv, err := volumes.Create(ctx, c.volume, volumes.CreateOpts{Size: o.SizeGB, Name: o.Name, VolumeType: o.Type, Metadata: map[string]string{attachMarkerKey: srv.ID}}, nil).Extract()
	if err != nil {
		return fmt.Errorf("create volume %q: %w", o.Name, err)
	}
	if err := checkID("the created volume id", nv.ID); err != nil {
		return err
	}
	if nv.Name != o.Name || nv.Size != o.SizeGB {
		return keptVolume(ew, nv.ID, fmt.Errorf("Cinder answered volume %s named %q of %d GiB, not %q of %d GiB asked: refusing to attach it", nv.ID, nv.Name, nv.Size, o.Name, o.SizeGB))
	}
	fmt.Fprintf(w, "volume created: id=%s name=%q size=%dGiB\n", nv.ID, o.Name, o.SizeGB)
	if got, err := findVolume(ctx, c, o.Name); err != nil || got == nil || got.ID != nv.ID {
		if err == nil {
			err = fmt.Errorf("the listing of volumes named %q does not show the volume just created", o.Name)
		}
		fmt.Fprintf(ew, "volume create: created volume %s; duplicate check failed: %s\n", nv.ID, cleanText(err.Error()))
		return fmt.Errorf("created volume %s: %w", nv.ID, err)
	}
	if err := waitFor(ctx, o, "volume "+nv.ID, "available", volStatus(c, nv.ID, false)); err != nil {
		return keptVolume(ew, nv.ID, err)
	}
	return finishAttach(ctx, c, srv, nv.ID, o, w, ew)
}

// volStatus reads a volume's status. With rollback, "available" is a failure:
// it is read after the attach request was accepted, when Nova has reserved the
// volume and Cinder sets it back to "available" if the compute host fails.
func volStatus(c *clients, id string, rollback bool) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		g, err := volumes.Get(ctx, c.volume, id).Extract()
		if err != nil {
			return "", err
		}
		if rollback && g.Status == "available" {
			return "error (rolled back to available: the attach did not complete)", nil
		}
		return g.Status, nil
	}
}

// waitFor is waitStatus bounded by --timeout in time, not only in polls.
func waitFor(ctx context.Context, o volAttachOpts, what, want string, get func(context.Context) (string, error)) error {
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	return waitStatus(ctx, what, o.Timeout, want, get)
}

func keptVolume(ew io.Writer, id string, err error) error {
	fmt.Fprintf(ew, "volume create incomplete: volume %s is kept; nothing was deleted\n", id)
	return err
}

// finishAttach attaches the available volume, waits for in-use and prints the
// device Nova reports.
func finishAttach(ctx context.Context, c *clients, srv *servers.Server, vol string, o volAttachOpts, w, ew io.Writer) error {
	if _, err := volumeattach.Create(ctx, c.compute, srv.ID, volumeattach.CreateOpts{VolumeID: vol}).Extract(); err != nil {
		return keptVolume(ew, vol, fmt.Errorf("attach volume %s to server %s: %w", vol, srv.Name, err))
	}
	if err := waitFor(ctx, o, "volume "+vol, "in-use", volStatus(c, vol, true)); err != nil {
		return keptVolume(ew, vol, err)
	}
	dev, err := deviceOf(ctx, c, srv.ID, vol)
	if err != nil {
		return keptVolume(ew, vol, err)
	}
	fmt.Fprintf(w, "attached: volume=%s name=%q size=%dGiB server=%s id=%s device=%s\n", vol, o.Name, o.SizeGB, q(srv.Name), srv.ID, dev)
	return nil
}

// existingVolume judges the volume that already bears the name: exit 0 only
// when this server has it (or when the kept, available volume is attached now);
// every other state is refused, because the server would have no disk.
func existingVolume(ctx context.Context, c *clients, srv *servers.Server, v *volumes.Volume, o volAttachOpts, w, ew io.Writer) error {
	if err := checkID("the existing volume id", v.ID); err != nil {
		return err
	}
	fmt.Fprintf(w, "volume %q already exists: id=%s size=%dGiB status=%s; not creating another\n", o.Name, v.ID, v.Size, q(v.Status))
	if v.Size != o.SizeGB {
		return fmt.Errorf("volume %s is %d GiB, not the %d GiB asked: refusing", v.ID, v.Size, o.SizeGB)
	}
	if o.Type != "" && v.VolumeType != o.Type {
		return fmt.Errorf("volume %s has type %s, not the %s asked: refusing", v.ID, q(v.VolumeType), q(o.Type))
	}
	device := ""
	for _, a := range v.Attachments {
		if a.ServerID != srv.ID {
			return fmt.Errorf("volume %s is attached to another server (id=%s device=%s): refusing", v.ID, q(a.ServerID), q(a.Device))
		}
		device = a.Device
	}
	switch {
	case v.Status == "in-use" && len(v.Attachments) > 0:
		if _, err := checkDevice(v.ID, device); err != nil {
			return err
		}
		fmt.Fprintf(w, "already attached to server %s id=%s device=%s\n", q(srv.Name), srv.ID, device)
		return nil
	case v.Status == "available" && len(v.Attachments) == 0:
		if !provablyBlank(v) {
			return fmt.Errorf("volume %s is not provably empty (bootable %s, snapshot %s, source volume %s, %d image properties): refusing to attach it as a new disk", v.ID, q(v.Bootable), q(v.SnapshotID), q(v.SourceVolID), len(v.VolumeImageMetadata))
		}
		if !madeForServer(v, srv.ID) {
			return fmt.Errorf("volume %s was not created by volume create for server %s (its metadata has no %s=%s): refusing to reuse a volume that may hold data; delete it or choose another --name", v.ID, srv.ID, attachMarkerKey, srv.ID)
		}
		fmt.Fprintf(w, "plan: attach the existing volume %s to server %s id=%s status=%s\n", v.ID, q(srv.Name), srv.ID, srv.Status)
		if !o.Confirm {
			fmt.Fprintln(w, "dry run: nothing sent; pass --confirm to act")
			return nil
		}
		return finishAttach(ctx, c, srv, v.ID, o, w, ew)
	}
	if len(v.Attachments) > 0 {
		return fmt.Errorf("volume %s is in state %s on server %s, not attached yet (in-use is the only state that counts): refusing", v.ID, q(v.Status), q(srv.Name))
	}
	return fmt.Errorf("volume %s is %q and not attached to server %s: refusing", v.ID, v.Status, srv.Name)
}

// attachMarkerKey is the Cinder volume metadata key volume create writes at
// create time; its value is the id of the server the volume was made for.
// Cinder cannot tell a volume never used from one used and detached, so only a
// volume carrying this mark for this very server is resumed.
const attachMarkerKey = "osvm-volume-attach-server"

func madeForServer(v *volumes.Volume, serverID string) bool {
	got, ok := v.Metadata[attachMarkerKey]
	return ok && serverID != "" && got == serverID
}

// provablyBlank: a volume made from a snapshot, a volume or an image, or marked
// bootable, holds somebody's data and is not the empty disk that was asked for.
func provablyBlank(v *volumes.Volume) bool {
	return v.SnapshotID == "" && v.SourceVolID == "" && len(v.VolumeImageMetadata) == 0 && (v.Bootable == "" || v.Bootable == "false")
}
