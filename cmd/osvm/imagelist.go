package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/image/v2/images"
	"github.com/spf13/cobra"
)

// imageRow is one Glance image, as printed.
type imageRow struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Visibility string `json:"visibility"`
	Owner      string `json:"owner"`
	SizeBytes  int64  `json:"size_bytes"`
	CreatedAt  string `json:"created_at"`
}

func imageRowOf(im images.Image) imageRow {
	return imageRow{
		ID: im.ID, Name: im.Name, Status: string(im.Status), Visibility: string(im.Visibility),
		Owner: im.Owner, SizeBytes: im.SizeBytes, CreatedAt: im.CreatedAt.UTC().Format(time.RFC3339),
	}
}

// line prints a row; every API-derived text is quoted when needed so it cannot
// forge a field.
func (r imageRow) line(w io.Writer) {
	fmt.Fprintf(w, "image=%s status=%s visibility=%s size=%dB created_at=%s owner=%s name=%q\n",
		token(r.ID), token(r.Status), token(r.Visibility), r.SizeBytes, r.CreatedAt, token(r.Owner), r.Name)
}

func imageListCmd(cloud *string) *cobra.Command {
	var private, asJSON bool
	c := &cobra.Command{
		Use:   "list",
		Short: "list the Glance images the project can see: id, name, status, visibility, owner, size, created_at (read-only)",
		Long: "Reads GET /v2/images (every page, to the end, at most 50 pages) and changes nothing.\n" +
			"One line per image; --private keeps only the private images (the ones image delete may remove).\n" +
			"Free text (the name) is quoted so it cannot forge a field. A listing that cannot be completed prints\n" +
			"NOTHING as an answer and ends with an UNREAD error and exit status 4: it is not the same as 0 images.\n" +
			"--json prints one object, {\"count\":N,\"images\":[...]}.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			return listImages(cmd.Context(), *cloud, private, asJSON, cmd.OutOrStdout())
		},
	}
	c.Flags().BoolVar(&private, "private", false, "keep only the private images")
	c.Flags().BoolVar(&asJSON, "json", false, "print one JSON object instead of lines")
	return c
}

func listImages(ctx context.Context, cloud string, private, asJSON bool, w io.Writer) error {
	c, err := connectBounded(ctx, cloud)
	if err != nil {
		return unread("images of %q: %w", cloud, err)
	}
	opts := images.ListOpts{}
	if private {
		opts.Visibility = images.ImageVisibilityPrivate
	}
	all, err := collectCapped(ctx, images.List(c.image, opts), images.ExtractImages)
	if err != nil {
		return unread("images of %q could not be listed completely: %w", cloud, err)
	}
	rows := make([]imageRow, 0, len(all))
	seen := map[string]bool{}
	for _, im := range all {
		if seen[im.ID] {
			return unread("image %q listed twice: the pages loop", im.ID)
		}
		seen[im.ID] = true
		rows = append(rows, imageRowOf(im))
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Name != rows[j].Name {
			return rows[i].Name < rows[j].Name
		}
		return rows[i].ID < rows[j].ID
	})
	if asJSON {
		return printJSON(w, struct {
			Count  int        `json:"count"`
			Images []imageRow `json:"images"`
		}{len(rows), rows})
	}
	for _, r := range rows {
		r.line(w)
	}
	if len(rows) == 0 {
		fmt.Fprintln(w, "0 images")
		return nil
	}
	fmt.Fprintf(w, "%d images\n", len(rows))
	return nil
}
