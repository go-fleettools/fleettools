package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumes"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/keypairs"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/volumeattach"
	"github.com/gophercloud/gophercloud/v2/openstack/image/v2/images"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/ports"
	"github.com/spf13/cobra"
)

type restoreOpts struct {
	Manifest             string
	Confirm, Wait, AnyIP bool
	Timeout              time.Duration
	WithoutVolume        []string
}

func restoreCmd(cloud *string) *cobra.Command {
	var o restoreOpts
	c := &cobra.Command{
		Use:   "restore",
		Short: "boot a server again from a manifest written by backup: same image, flavor, keypair, groups, network and fixed IP; reattach its volumes; dry run unless --confirm",
		Long: "Restore reads the manifest, checks that it was written in the project of the token, that the image is active, was made from the\n" +
			"manifest's server and has the size and checksum the manifest records, that no server of that name exists yet, that every volume to reattach is available and that each fixed IP is free, and\n" +
			"prints the plan. A fixed IP that another port holds is reported and REFUSED unless --any-ip lets Nova pick another address on that\n" +
			"network. With --confirm it boots the server, then reattaches the volumes (on their old device names) once it is ACTIVE: Nova\n" +
			"attaches to an ACTIVE server only, so restore waits for ACTIVE whenever a volume is to be reattached. The project's cores and ram in use are\n" +
			"printed before and after. Booting needs the cores backup freed: Nova answers 403 when the quota has no room. The server boots in\n" +
			"the availability zone of the manifest. NOT RESTORED: floating IPs, user data, tags, server groups and scheduler hints, config\n" +
			"drive, the server description, port settings, ephemeral and swap disks, and the content of memory.\n" +
			"A volume of the manifest that was deleted on purpose makes restore fail naming this flag, but only when Cinder answers 404 with its\n" +
			"itemNotFound body (any other 404 gets the generic volume error); list its id with --without-volume (repeatable) to\n" +
			"restore without it: the id must be in the manifest and Cinder must answer 404 with its itemNotFound body for it (a volume that still\n" +
			"exists, in any status, is refused: reattach it; a 404 without that body is refused too: --without-volume trusts Cinder's itemNotFound\n" +
			"answer and nothing else), the plan says it will NOT be reattached, and only the volumes really reattached make restore wait for ACTIVE.\n" +
			"Nova API: https://docs.openstack.org/api-ref/compute/#create-server and #attach-a-volume-to-an-instance",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			if o.Manifest == "" {
				return errors.New("--manifest is required")
			}
			if o.Timeout <= 0 {
				return errors.New(shelveWaitBound)
			}
			return restore(cmd.Context(), *cloud, o, cmd.OutOrStdout())
		},
	}
	f := c.Flags()
	f.StringVar(&o.Manifest, "manifest", "", "manifest file written by osvm server backup (required)")
	f.BoolVar(&o.Confirm, "confirm", false, "act; without it the plan is printed and nothing is created")
	f.BoolVar(&o.Wait, "wait", false, "wait until the server is ACTIVE and its volumes are attached, bounded by --timeout")
	f.BoolVar(&o.AnyIP, "any-ip", false, "when a fixed IP of the manifest is taken, let Nova pick another address on that network instead of refusing")
	f.StringArrayVar(&o.WithoutVolume, "without-volume", nil, "id of a manifest volume that was deleted on purpose: restore without it (repeatable); refused when the id is not in the manifest or the volume still exists")
	f.DurationVar(&o.Timeout, "timeout", 10*time.Minute, "bound of each wait")
	return c
}

// cinderVolumeGone reports whether err is Cinder's own "volume not found" answer: a 404 whose body is
// {"itemNotFound": {...}}. Any other 404 (a proxy, a wrong path) is not proof the volume is gone; raw is its body, clipped when it is not Cinder's.
func cinderVolumeGone(err error) (gone bool, raw string) {
	var ue gophercloud.ErrUnexpectedResponseCode
	if !errors.As(err, &ue) || ue.Actual != 404 {
		return false, ""
	}
	// encoding/json matches struct field names case-insensitively, so look the exact key up in a map.
	var b map[string]json.RawMessage
	if json.Unmarshal(ue.Body, &b) == nil {
		// the value must be a JSON object: null, a string, a number or an array is not Cinder's answer.
		var item map[string]json.RawMessage
		if v, ok := b["itemNotFound"]; ok && json.Unmarshal(v, &item) == nil && item != nil {
			return true, string(ue.Body)
		}
	}
	return false, clipBody(string(ue.Body))
}

// maxRawBody bounds the body quoted in an error: a proxy's 404 page can be a whole HTML document.
const maxRawBody = 256

// clipBody returns raw cut to maxRawBody bytes, with a visible marker of the full length when it was cut.
func clipBody(raw string) string {
	if len(raw) <= maxRawBody {
		return raw
	}
	cut := maxRawBody
	for cut > 0 && !utf8.RuneStart(raw[cut]) { // never end the quote inside a multi-byte character
		cut--
	}
	return fmt.Sprintf("%s…(%d bytes)", raw[:cut], len(raw))
}

// withoutVolumes turns the --without-volume ids into a set, refusing an id the manifest does not list.
func withoutVolumes(m *manifest, ids []string) (map[string]bool, error) {
	skip := make(map[string]bool, len(ids))
	for _, id := range ids {
		found := false
		for _, v := range m.Volumes {
			if v.ID == id {
				found = true
			}
		}
		if !found {
			return nil, fmt.Errorf("--without-volume %s: not a volume of the manifest: refusing", id)
		}
		skip[id] = true
	}
	return skip, nil
}

func restore(ctx context.Context, cloud string, o restoreOpts, w io.Writer) error {
	m, err := readManifest(o.Manifest)
	if err != nil {
		return err
	}
	skip, err := withoutVolumes(m, o.WithoutVolume)
	if err != nil {
		return err
	}
	c, err := connect(ctx, cloud)
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "project:", projectName(c.provider))
	img, err := images.Get(ctx, c.image, m.ImageID).Extract()
	if err != nil {
		return fmt.Errorf("image %s: %w", m.ImageID, err)
	}
	if img.Status != images.ImageStatusActive {
		return fmt.Errorf("image %s is %q, not active: refusing", m.ImageID, img.Status)
	}
	if p := projectID(c.provider); m.Project != p {
		return fmt.Errorf("the manifest was written in project %q and this token is for project %q: refusing", m.Project, p)
	}
	if owner, _ := img.Properties["instance_uuid"].(string); owner != m.Server.ID {
		return fmt.Errorf("image %s does not say it was made from server %s (instance_uuid %q): refusing", m.ImageID, m.Server.ID, owner)
	}
	if img.SizeBytes != m.ImageSize || imageHash(img) != m.ImageChecksum {
		return fmt.Errorf("image %s is not the one the manifest was written with (size %d, checksum %q; manifest %d, %q): refusing", m.ImageID, img.SizeBytes, imageHash(img), m.ImageSize, m.ImageChecksum)
	}
	same, err := collect(ctx, servers.List(c.compute, servers.ListOpts{Name: "^" + regexp.QuoteMeta(m.Server.Name) + "$"}), servers.ExtractServers)
	if err != nil {
		return fmt.Errorf("look for a server already named %q: %w", m.Server.Name, err)
	}
	for _, s := range same {
		if s.Name == m.Server.Name {
			return fmt.Errorf("a server named %q already exists (id %s): the manifest was restored already? refusing to boot a second one", m.Server.Name, s.ID)
		}
	}
	if len(m.Volumes) > 0 && c.volume == nil {
		return errors.New("the manifest has volumes and the catalog has no block storage service: refusing")
	}
	attach := make([]manifestVolume, 0, len(m.Volumes))
	for _, v := range m.Volumes {
		got, err := volumes.Get(ctx, c.volume, v.ID).Extract()
		if gone, raw := cinderVolumeGone(err); gone {
			if !skip[v.ID] {
				return fmt.Errorf("volume %s is gone (404); pass --without-volume %s to restore without it", v.ID, v.ID)
			}
			continue
		} else if skip[v.ID] && gophercloud.ResponseCodeIs(err, 404) {
			return fmt.Errorf("volume %s: Cinder answered 404 without an itemNotFound body (%q): not treated as gone, refusing --without-volume", v.ID, raw)
		}
		if err != nil {
			return fmt.Errorf("volume %s: %w", v.ID, err)
		}
		if skip[v.ID] {
			return fmt.Errorf("volume %s still exists (status %q): refusing to drop it with --without-volume", v.ID, got.Status)
		}
		if got.Status != "available" {
			return fmt.Errorf("volume %s is %q, not available: refusing", v.ID, got.Status)
		}
		attach = append(attach, v)
	}
	nets := make([]servers.Network, 0, len(m.Networks))
	var taken []string
	for _, n := range m.Networks {
		sn := servers.Network{UUID: n.ID, FixedIP: n.FixedIP}
		if n.FixedIP != "" {
			ps, err := collect(ctx, ports.List(c.network, ports.ListOpts{NetworkID: n.ID, FixedIPs: []ports.FixedIPOpts{{IPAddress: n.FixedIP}}}), ports.ExtractPorts)
			if err != nil {
				return fmt.Errorf("look for a port holding %s on %s: %w", n.FixedIP, n.Name, err)
			}
			if len(ps) > 0 {
				taken = append(taken, fmt.Sprintf("fixed IP %s on network %s is taken by port %s", n.FixedIP, n.Name, ps[0].ID))
				sn.FixedIP = ""
			}
		}
		nets = append(nets, sn)
	}
	for _, t := range taken {
		fmt.Fprintln(w, t)
	}
	if len(taken) > 0 && !o.AnyIP {
		return fmt.Errorf("%d fixed IP(s) of the manifest are taken: refusing (pass --any-ip to take another address)", len(taken))
	}
	fmt.Fprintf(w, "plan: boot server %q from image %q (%s) flavor=%s keypair=%q security-groups=%q networks=%d\n", m.Server.Name, m.ImageName, m.ImageID, m.FlavorID, m.Keypair, m.SecurityGroups, len(nets))
	for _, v := range m.Volumes {
		dev := v.Device
		if dev == "" {
			dev = "auto"
		}
		if skip[v.ID] {
			fmt.Fprintf(w, "plan: volume %s (%s) is gone and will NOT be reattached (--without-volume)\n", v.ID, dev)
			continue
		}
		fmt.Fprintf(w, "plan: reattach volume %s as %s\n", v.ID, dev)
	}
	if !o.Confirm {
		fmt.Fprintln(w, "dry run: nothing created; pass --confirm to act")
		return nil
	}
	printUsage(w, "before", readUsage(ctx, c))
	copts := servers.CreateOpts{
		Name: m.Server.Name, FlavorRef: m.FlavorID, ImageRef: m.ImageID,
		Networks: nets, SecurityGroups: m.SecurityGroups, Metadata: m.Metadata, AvailabilityZone: m.Zone,
	}
	srv, err := servers.Create(ctx, c.compute, keypairs.CreateOptsExt{CreateOptsBuilder: copts, KeyName: m.Keypair}, nil).Extract()
	if err != nil {
		return fmt.Errorf("boot %s: %w", m.Server.Name, err)
	}
	fmt.Fprintf(w, "server created: %s id=%s\n", m.Server.Name, srv.ID)
	if o.Wait || len(attach) > 0 {
		never := func(string) bool { return false }
		if _, err := pollServerStatus(ctx, c, *srv, o.Timeout, "ACTIVE", func(s string) bool { return s == "ACTIVE" }, never); err != nil {
			return err
		}
		fmt.Fprintf(w, "server ACTIVE: %s id=%s\n", m.Server.Name, srv.ID)
	}
	for _, v := range attach {
		if _, err := volumeattach.Create(ctx, c.compute, srv.ID, volumeattach.CreateOpts{VolumeID: v.ID, Device: v.Device}).Extract(); err != nil {
			return fmt.Errorf("attach volume %s to %s: %w (the server %s is kept)", v.ID, m.Server.Name, err, srv.ID)
		}
		wctx, cancel := context.WithTimeout(ctx, o.Timeout)
		err := volumes.WaitForStatus(wctx, c.volume, v.ID, "in-use")
		cancel()
		if err != nil {
			return fmt.Errorf("volume %s did not become in-use: %w", v.ID, err)
		}
		fmt.Fprintf(w, "volume attached: %s\n", v.ID)
	}
	printUsage(w, "after", readUsage(ctx, c))
	fmt.Fprintf(w, "restored: %s id=%s\n", m.Server.Name, srv.ID)
	return nil
}
