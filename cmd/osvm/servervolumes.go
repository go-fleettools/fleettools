package main

import (
	"context"
	"errors"
	"fmt"
	"io"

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
	if len(s.AttachedVolumes) == 0 {
		fmt.Fprintf(w, "server %s has no attached volume\n", server)
		return nil
	}
	for _, a := range s.AttachedVolumes {
		v, err := volumes.Get(ctx, c.volume, a.ID).Extract()
		if err != nil {
			return fmt.Errorf("volume %s of server %s: %w", a.ID, server, err)
		}
		fmt.Fprintf(w, "volume=%s size=%dGiB bootable=%s snapshot_id=%s image_id=%s image_name=%s\n",
			v.ID, v.Size, v.Bootable, v.SnapshotID, v.VolumeImageMetadata["image_id"], v.VolumeImageMetadata["image_name"])
	}
	return nil
}
