package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumes"
	"github.com/gophercloud/gophercloud/v2/pagination"
	"github.com/spf13/cobra"
)

// Exit statuses of the read verbs: a volume that is not there is NOT an answer
// that could not be read.
const (
	exitNotFound = 3
	exitUnread   = 4
)

// volumeGroupCmd is `osvm volume <verb>`; the flat volume-* commands it
// replaces were removed outright (no aliases).
func volumeGroupCmd(cloud *string) *cobra.Command {
	return resourceGroup("volume", "Cinder volumes: list, show, create, extend, detach, delete, snapshot",
		volumeListCmd(cloud), volumeShowCmd(cloud), volumeCreateCmd(cloud),
		volumeExtendCmd(cloud), volumeDetachCmd(cloud),
		volumeDeleteCmd(cloud), volumeSnapshotCmd(cloud))
}

// volumeRow is one Cinder volume, as printed.
type volumeRow struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Status      string            `json:"status"`
	SizeGiB     int               `json:"size_gib"`
	Bootable    string            `json:"bootable"`
	CreatedAt   string            `json:"created_at"`
	Attachments []string          `json:"attachments"`
	Unattached  bool              `json:"unattached"`
	Metadata    map[string]string `json:"metadata"`
}

// rowOf builds a row. A volume is reported unattached (an orphan candidate)
// only when it has no attachment AND its status is "available": the Cinder v3
// api-ref (Block Storage v3, "List accounts with details", volume status
// table) says "reserved" = reserved for attaching or shelved, and lists
// attaching, detaching, in-use, maintenance and error_* too; none of those is
// an orphan, though Cinder's view lists only ATTACHED attachments.
func rowOf(v volumes.Volume) (volumeRow, error) {
	if v.ID == "" {
		return volumeRow{}, errors.New("a volume without an id")
	}
	ids := []string{}
	for _, a := range v.Attachments {
		ids = append(ids, a.ServerID)
	}
	sort.Strings(ids)
	md := v.Metadata
	if md == nil {
		md = map[string]string{}
	}
	return volumeRow{
		ID: v.ID, Name: v.Name, Status: v.Status, SizeGiB: v.Size, Bootable: v.Bootable,
		CreatedAt: v.CreatedAt.UTC().Format(time.RFC3339), Attachments: ids,
		Unattached: len(ids) == 0 && v.Status == "available", Metadata: md,
	}, nil
}

// token prints an API-derived id or status as is when it is made of
// [A-Za-z0-9_.-] only, quoted (control characters escaped) otherwise, so a
// hostile value cannot forge a field, a line or a terminal sequence.
func token(s string) string {
	if s == "" {
		return `""`
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-') {
			return fmt.Sprintf("%q", s)
		}
	}
	return s
}

// line prints a row; every API-derived text (id, status, name, metadata) is
// quoted when needed so it cannot forge a field.
func (r volumeRow) line(w io.Writer) {
	att, _ := json.Marshal(r.Attachments)
	md, _ := json.Marshal(r.Metadata)
	fmt.Fprintf(w, "volume=%s status=%s size=%dGiB bootable=%q created_at=%s unattached=%t attachments=%s name=%q metadata=%s\n",
		token(r.ID), token(r.Status), r.SizeGiB, r.Bootable, r.CreatedAt, r.Unattached, att, r.Name, md)
}

func volumeListCmd(cloud *string) *cobra.Command {
	var unattached, asJSON bool
	c := &cobra.Command{
		Use:   "list",
		Short: "list every Cinder volume of the project: id, name, status, size, bootable, created_at, attached server ids, metadata (read-only)",
		Long: "Reads GET /volumes/detail of the project (every page, to the end, at most 50 pages) and changes nothing.\n" +
			"One line per volume; unattached=true marks a volume with no attachment and status available (not reserved, attaching, detaching...), so an orphan stands out\n" +
			"(--unattached keeps only those). Free text (name, metadata) is quoted so it cannot forge a field.\n" +
			"An empty project prints \"0 volumes\". A listing that cannot be completed (sign-in, HTTP error, a\n" +
			"page that does not decode, a page that repeats a volume, a listing of more than 50 pages) prints NOTHING as an answer and ends with\n" +
			"an UNREAD error and exit status 4: it is not the same as 0 volumes. --json prints one object,\n" +
			"{\"count\":N,\"volumes\":[...]}.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			return listVolumes(cmd.Context(), *cloud, unattached, asJSON, cmd.OutOrStdout())
		},
	}
	c.Flags().BoolVar(&unattached, "unattached", false, "keep only the volumes with no attachment and status available")
	c.Flags().BoolVar(&asJSON, "json", false, "print one JSON object instead of lines")
	return c
}

func unread(format string, a ...any) error {
	return &exitError{exitUnread, fmt.Errorf("UNREAD: "+format, a...)}
}

func listVolumes(ctx context.Context, cloud string, onlyUnattached, asJSON bool, w io.Writer) error {
	c, err := connectBounded(ctx, cloud)
	if err != nil {
		return unread("volumes of %q: %w", cloud, err)
	}
	rows, err := readVolumes(ctx, volumes.List(c.volume, volumes.ListOpts{}))
	if err != nil {
		return unread("volumes of %q could not be listed completely: %w", cloud, err)
	}
	if onlyUnattached {
		kept := rows[:0]
		for _, r := range rows {
			if r.Unattached {
				kept = append(kept, r)
			}
		}
		rows = kept
	}
	if asJSON {
		return printJSON(w, struct {
			Count   int         `json:"count"`
			Volumes []volumeRow `json:"volumes"`
		}{len(rows), rows})
	}
	orphans := 0
	for _, r := range rows {
		if r.Unattached {
			orphans++
		}
		r.line(w)
	}
	if len(rows) == 0 {
		fmt.Fprintln(w, "0 volumes")
		return nil
	}
	fmt.Fprintf(w, "%d volumes (%d unattached)\n", len(rows), orphans)
	return nil
}

// printJSON writes v indented; plain strings, ints and bools cannot fail to marshal.
func printJSON(w io.Writer, v any) error {
	b, _ := json.MarshalIndent(v, "", "  ")
	_, err := fmt.Fprintf(w, "%s\n", b)
	return err
}

// extractVolumes is a variable so a test can make the per-page decode fail:
// the pager decodes each page once before calling back, so with the real
// extractor that branch is not reachable from the wire.
var extractVolumes = volumes.ExtractVolumes

// readVolumes walks every page; a page that fails or does not decode, or a
// volume seen twice (a next link that loops), ends in an error and no rows.
func readVolumes(ctx context.Context, p pagination.Pager) ([]volumeRow, error) {
	pageRows := func(page pagination.Page) ([]volumeRow, error) {
		vs, err := extractVolumes(page)
		if err != nil {
			return nil, err
		}
		out := make([]volumeRow, 0, len(vs))
		for _, v := range vs {
			r, err := rowOf(v)
			if err != nil {
				return nil, err
			}
			out = append(out, r)
		}
		return out, nil
	}
	all, err := collectCapped(ctx, p, pageRows)
	if err != nil {
		return nil, err
	}
	rows := []volumeRow{}
	seen := map[string]bool{}
	for _, r := range all {
		if seen[r.ID] {
			return nil, fmt.Errorf("volume %q listed twice: the pages loop", r.ID)
		}
		seen[r.ID] = true
		rows = append(rows, r)
	}
	return rows, nil
}

func volumeShowCmd(cloud *string) *cobra.Command {
	var asJSON bool
	c := &cobra.Command{
		Use:   "show ID",
		Short: "show one Cinder volume with the same fields as list (read-only); exit 3 if it does not exist, 4 if the answer could not be read",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			if err := checkID("volume", args[0]); err != nil {
				return err
			}
			return showVolume(cmd.Context(), *cloud, args[0], asJSON, cmd.OutOrStdout())
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "print the volume as a JSON object")
	return c
}

func showVolume(ctx context.Context, cloud, id string, asJSON bool, w io.Writer) error {
	c, err := connectBounded(ctx, cloud)
	if err != nil {
		return unread("volume %s of %q: %w", id, cloud, err)
	}
	v, err := volumes.Get(ctx, c.volume, id).Extract()
	if err != nil {
		if gophercloud.ResponseCodeIs(err, 404) {
			return &exitError{exitNotFound, fmt.Errorf("volume %s not found: %w", id, err)}
		}
		return unread("volume %s could not be read: %w", id, err)
	}
	r, err := rowOf(*v)
	if err != nil {
		return unread("volume %s: %w", id, err)
	}
	if r.ID != id {
		return unread("volume %s: the answer is for volume %q", id, r.ID)
	}
	if asJSON {
		return printJSON(w, r)
	}
	r.line(w)
	return nil
}
