package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/snapshots"
	"github.com/gophercloud/gophercloud/v2/pagination"
	"github.com/spf13/cobra"
)

// snapshotDeleteTimeout bounds the wait for a deleted snapshot to disappear.
const snapshotDeleteTimeout = 10 * time.Minute

// snapshotGroupCmd is `osvm snapshot`. Creating one stays `osvm volume
// snapshot`: it is an action on a volume.
func snapshotGroupCmd(cloud *string) *cobra.Command {
	return resourceGroup("snapshot", "Cinder snapshots: list, show, delete",
		snapshotListCmd(cloud), snapshotShowCmd(cloud), snapshotDeleteCmd(cloud))
}

// snapshotRow is one Cinder snapshot, as printed.
type snapshotRow struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	SizeGiB   int    `json:"size_gib"`
	VolumeID  string `json:"volume_id"`
	CreatedAt string `json:"created_at"`
}

func snapshotRowOf(s snapshots.Snapshot) (snapshotRow, error) {
	if s.ID == "" {
		return snapshotRow{}, errors.New("a snapshot without an id in the answer")
	}
	return snapshotRow{
		ID: s.ID, Name: s.Name, Status: s.Status, SizeGiB: s.Size, VolumeID: s.VolumeID,
		CreatedAt: s.CreatedAt.UTC().Format(time.RFC3339),
	}, nil
}

func (r snapshotRow) line(w io.Writer) {
	fmt.Fprintf(w, "snapshot=%s status=%s size=%dGiB volume=%s created_at=%s name=%q\n",
		token(r.ID), token(r.Status), r.SizeGiB, token(r.VolumeID), token(r.CreatedAt), r.Name)
}

func snapshotListCmd(cloud *string) *cobra.Command {
	var asJSON bool
	c := &cobra.Command{
		Use:   "list",
		Short: "list every Cinder snapshot of the project: id, status, size, source volume, created_at, name (read-only)",
		Long: "Reads every page of the project's snapshots (at most 50 pages) and changes nothing.\n" +
			"An empty project prints \"0 snapshots\". A listing that cannot be completed prints NOTHING as an\n" +
			"answer and ends with an UNREAD error and exit status 4: it is not the same as 0 snapshots.\n" +
			"--json prints one object, {\"count\":N,\"snapshots\":[...]}.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			return listSnapshots(cmd.Context(), *cloud, asJSON, cmd.OutOrStdout())
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "print one JSON object instead of lines")
	return c
}

func listSnapshots(ctx context.Context, cloud string, asJSON bool, w io.Writer) error {
	c, err := connectBounded(ctx, cloud)
	if err != nil {
		return unread("snapshots of %q: %w", cloud, err)
	}
	rows, err := readSnapshots(ctx, snapshots.List(c.volume, snapshots.ListOpts{}))
	if err != nil {
		return unread("snapshots of %q could not be listed completely: %w", cloud, err)
	}
	if asJSON {
		return printJSON(w, struct {
			Count     int           `json:"count"`
			Snapshots []snapshotRow `json:"snapshots"`
		}{len(rows), rows})
	}
	for _, r := range rows {
		r.line(w)
	}
	fmt.Fprintf(w, "%d snapshots\n", len(rows))
	return nil
}

// extractSnapshots is a variable so a test can make the per-page decode fail
// (see extractVolumes).
var extractSnapshots = snapshots.ExtractSnapshots

// readSnapshots walks every page; a page that fails or does not decode, or a
// snapshot seen twice (a next link that loops), ends in an error and no rows.
func readSnapshots(ctx context.Context, p pagination.Pager) ([]snapshotRow, error) {
	all, err := collectCapped(ctx, p, func(pg pagination.Page) ([]snapshots.Snapshot, error) { return extractSnapshots(pg) })
	if err != nil {
		return nil, err
	}
	rows := []snapshotRow{}
	seen := map[string]bool{}
	for _, s := range all {
		r, err := snapshotRowOf(s)
		if err != nil {
			return nil, err
		}
		if seen[r.ID] {
			return nil, fmt.Errorf("snapshot %q listed twice: the pages loop", r.ID)
		}
		seen[r.ID] = true
		rows = append(rows, r)
	}
	return rows, nil
}

func snapshotShowCmd(cloud *string) *cobra.Command {
	var asJSON bool
	c := &cobra.Command{
		Use:   "show ID",
		Short: "show one Cinder snapshot with the same fields as list (read-only); exit 3 if it does not exist, 4 if the answer could not be read",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			if err := checkID("snapshot", args[0]); err != nil {
				return err
			}
			return showSnapshot(cmd.Context(), *cloud, args[0], asJSON, cmd.OutOrStdout())
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "print the snapshot as a JSON object")
	return c
}

func showSnapshot(ctx context.Context, cloud, id string, asJSON bool, w io.Writer) error {
	c, err := connectBounded(ctx, cloud)
	if err != nil {
		return unread("snapshot %s of %q: %w", id, cloud, err)
	}
	s, err := snapshots.Get(ctx, c.volume, id).Extract()
	if err != nil {
		if gophercloud.ResponseCodeIs(err, 404) {
			return &exitError{exitNotFound, fmt.Errorf("snapshot %s not found: %w", id, err)}
		}
		return unread("snapshot %s could not be read: %w", id, err)
	}
	// Extract gives nil and no error for a 200 answer without a "snapshot" key
	// (the id "detail" reaches the listing).
	if s == nil {
		return unread("snapshot %s: the answer holds no snapshot", id)
	}
	r, err := snapshotRowOf(*s)
	if err != nil {
		return unread("snapshot %s: %w", id, err)
	}
	if r.ID != id {
		return unread("snapshot %s: the answer is for snapshot %q", id, r.ID)
	}
	if asJSON {
		return printJSON(w, r)
	}
	r.line(w)
	return nil
}

func snapshotDeleteCmd(cloud *string) *cobra.Command {
	var o idName
	c := &cobra.Command{
		Use:   "delete",
		Short: "delete one Cinder snapshot by id and name (dry run unless --confirm)",
		Long: "Deletes the snapshot whose id AND name both match exactly, then waits until it is gone.\n" +
			"Only a snapshot in status available or error is deleted. Its source volume is not touched.\n" +
			"A snapshot without a name, or with one of *?[] in its name, is refused.\n" +
			"Exit status 3 means the snapshot does not exist.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			if err := o.validate(); err != nil {
				return err
			}
			if err := checkID("snapshot", o.ID); err != nil {
				return err
			}
			return snapshotDelete(cmd.Context(), *cloud, o, cmd.OutOrStdout())
		},
	}
	f := c.Flags()
	f.StringVar(&o.ID, "id", "", "snapshot id (exact, required)")
	f.StringVar(&o.Name, "name", "", "snapshot name (exact, required, must match the id's snapshot)")
	f.BoolVar(&o.Confirm, "confirm", false, "act; without it the plan is printed and nothing is deleted")
	return c
}

func snapshotDelete(ctx context.Context, cloud string, o idName, w io.Writer) error {
	c, err := connectBounded(ctx, cloud)
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "project:", cleanText(projectName(c.provider)))
	s, err := snapshots.Get(ctx, c.volume, o.ID).Extract()
	if err != nil {
		if gophercloud.ResponseCodeIs(err, 404) {
			return &exitError{exitNotFound, fmt.Errorf("snapshot %s not found: %w", o.ID, err)}
		}
		return fmt.Errorf("read snapshot %s: %w", o.ID, err)
	}
	if s == nil {
		return fmt.Errorf("snapshot %s: the answer holds no snapshot: nothing is deleted", o.ID)
	}
	if s.ID != o.ID {
		return fmt.Errorf("snapshot %s: the answer is for snapshot %q: nothing is deleted", o.ID, s.ID)
	}
	// Cinder may leave the project out; when it names one, it must be ours.
	if pid := projectID(c.provider); s.ProjectID != "" && s.ProjectID != pid {
		return fmt.Errorf("snapshot %s belongs to project %q, not %q: nothing is deleted", o.ID, s.ProjectID, pid)
	}
	if s.Name != o.Name {
		return fmt.Errorf("snapshot %s is named %q, not %q: nothing is deleted", o.ID, s.Name, o.Name)
	}
	if s.Status != "available" && s.Status != "error" {
		return fmt.Errorf("snapshot %s is in status %q, not available or error: nothing is deleted", o.ID, s.Status)
	}
	fmt.Fprintf(w, "plan: delete snapshot %s id=%s volume=%s size=%dGiB status=%s\n", q(s.Name), s.ID, q(s.VolumeID), s.Size, s.Status)
	if !o.Confirm {
		fmt.Fprintln(w, "dry run: nothing deleted; pass --confirm to act")
		return nil
	}
	if err := snapshots.Delete(ctx, c.volume, o.ID).ExtractErr(); err != nil {
		if gophercloud.ResponseCodeIs(err, 404) {
			return &exitError{exitNotFound, fmt.Errorf("snapshot %s disappeared before it was deleted: %w", o.ID, err)}
		}
		return fmt.Errorf("delete snapshot %s: %w", o.ID, err)
	}
	if err := waitGone(ctx, snapshotDeleteTimeout, "snapshot "+o.ID, func(ctx context.Context) error {
		now, err := snapshots.Get(ctx, c.volume, o.ID).Extract()
		if err != nil {
			return err
		}
		if now != nil && now.Status == "error_deleting" {
			return errors.New("its status is error_deleting: Cinder failed to delete it")
		}
		return nil
	}); err != nil {
		return fmt.Errorf("the DELETE was accepted, but %w", err)
	}
	fmt.Fprintf(w, "snapshot deleted: %s id=%s\n", q(s.Name), s.ID)
	return nil
}
