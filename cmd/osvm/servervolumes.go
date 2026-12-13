package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumes"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/spf13/cobra"
)

func serverVolumesCmd(cloud *string) *cobra.Command {
	var server string
	c := &cobra.Command{
		Use:   "server-volumes",
		Short: "list the volumes attached to one server: id, size, bootable, snapshot_id, image_id and image_name (read-only)",
		Long: "Reads the server (GET /servers/{id}, field os-extended-volumes:volumes_attached) and each attached volume\n" +
			"(GET /volumes/{id}: size, bootable, snapshot_id, volume_image_metadata), and changes nothing.\n" +
			"A volume with no snapshot or no image metadata prints an empty value.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			if server == "" {
				return errors.New("--server is required")
			}
			if err := checkID("--server", server); err != nil {
				return err
			}
			return serverVolumes(cmd.Context(), *cloud, server, cmd.OutOrStdout())
		},
	}
	c.Flags().StringVar(&server, "server", "", "server id")
	return c
}

func serverVolumes(ctx context.Context, cloud, server string, w io.Writer) error {
	c, err := connectBounded(ctx, cloud)
	if err != nil {
		return err
	}
	s, err := servers.Get(ctx, c.compute, server).Extract()
	if err != nil {
		if gophercloud.ResponseCodeIs(err, 404) {
			return fmt.Errorf("server %s not found: %w", server, err)
		}
		return fmt.Errorf("server %s: %w", server, err)
	}
	if s.ID != server {
		return fmt.Errorf("server %s: the answer is for server %q", server, s.ID)
	}
	if len(s.AttachedVolumes) == 0 {
		fmt.Fprintf(w, "server %s has no attached volume\n", server)
		return nil
	}
	for _, a := range s.AttachedVolumes {
		if err := checkID("volume id of server "+server, a.ID); err != nil {
			return err
		}
		v, err := volumes.Get(ctx, c.volume, a.ID).Extract()
		if err != nil {
			return fmt.Errorf("volume %s of server %s: %w", a.ID, server, err)
		}
		// free text from the cloud is quoted, image_name (chosen by an image
		// owner) last, so it cannot forge a field or a line
		fmt.Fprintf(w, "volume=%s size=%dGiB bootable=%q snapshot_id=%q image_id=%q image_name=%q\n",
			v.ID, v.Size, v.Bootable, v.SnapshotID, v.VolumeImageMetadata["image_id"], v.VolumeImageMetadata["image_name"])
	}
	return nil
}

// checkID refuses a value that is not a plain id: it is joined into a URL path
// as typed, so "/?#" would reach another endpoint, and a wildcard, a space or a
// control character is never part of an id.
func checkID(what, id string) error {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, "/?#*[]%\\") || strings.IndexFunc(id, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return fmt.Errorf("%s %q is not an id", what, id)
	}
	return nil
}
