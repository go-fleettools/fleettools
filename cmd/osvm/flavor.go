package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/flavors"
	"github.com/gophercloud/gophercloud/v2/pagination"
	"github.com/spf13/cobra"
)

// flavorGroupCmd is `osvm flavor`: read-only, flavors belong to the cloud's
// administrators.
func flavorGroupCmd(cloud *string) *cobra.Command {
	return resourceGroup("flavor", "Nova flavors: list, show", flavorListCmd(cloud), flavorShowCmd(cloud))
}

// flavorRow is one Nova flavor, as printed.
type flavorRow struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	VCPUs   int    `json:"vcpus"`
	RAMMiB  int    `json:"ram_mib"`
	DiskGiB int    `json:"disk_gib"`
}

// flavorRowOf refuses a flavor without an id, vCPU or memory: Nova requires all
// three, so a zero is a field the answer did not hold.
func flavorRowOf(f flavors.Flavor) (flavorRow, error) {
	if f.ID == "" {
		return flavorRow{}, errors.New("a flavor without an id in the answer")
	}
	if f.VCPUs <= 0 || f.RAM <= 0 {
		return flavorRow{}, fmt.Errorf("flavor %q without vcpus or ram in the answer", f.ID)
	}
	return flavorRow{ID: f.ID, Name: f.Name, VCPUs: f.VCPUs, RAMMiB: f.RAM, DiskGiB: f.Disk}, nil
}

func (r flavorRow) line(w io.Writer) {
	fmt.Fprintf(w, "flavor=%s vcpus=%d ram=%dMiB disk=%dGiB name=%q\n", token(r.ID), r.VCPUs, r.RAMMiB, r.DiskGiB, r.Name)
}

func flavorListCmd(cloud *string) *cobra.Command {
	var asJSON bool
	c := &cobra.Command{
		Use:   "list",
		Short: "list every Nova flavor the project can use: id, vcpus, ram, disk, name (read-only)",
		Long: "Reads every page of the flavors the project can use (at most 50 pages) and changes nothing.\n" +
			"A listing that cannot be completed prints NOTHING as an answer and ends with an UNREAD error\n" +
			"and exit status 4: it is not the same as 0 flavors.\n" +
			"--json prints one object, {\"count\":N,\"flavors\":[...]}.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			return listFlavors(cmd.Context(), *cloud, asJSON, cmd.OutOrStdout())
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "print one JSON object instead of lines")
	return c
}

func listFlavors(ctx context.Context, cloud string, asJSON bool, w io.Writer) error {
	c, err := connectBounded(ctx, cloud)
	if err != nil {
		return unread("flavors of %q: %w", cloud, err)
	}
	rows, err := readFlavors(ctx, flavors.ListDetail(c.compute, nil))
	if err != nil {
		return unread("flavors of %q could not be listed completely: %w", cloud, err)
	}
	if asJSON {
		return printJSON(w, struct {
			Count   int         `json:"count"`
			Flavors []flavorRow `json:"flavors"`
		}{len(rows), rows})
	}
	for _, r := range rows {
		r.line(w)
	}
	fmt.Fprintf(w, "%d flavors\n", len(rows))
	return nil
}

// extractFlavors is a variable so a test can make the per-page decode fail
// (see extractVolumes).
var extractFlavors = flavors.ExtractFlavors

// readFlavors walks every page; a page that fails or does not decode, or a
// flavor seen twice (a next link that loops), ends in an error and no rows.
func readFlavors(ctx context.Context, p pagination.Pager) ([]flavorRow, error) {
	all, err := collectCapped(ctx, p, func(pg pagination.Page) ([]flavors.Flavor, error) { return extractFlavors(pg) })
	if err != nil {
		return nil, err
	}
	rows := []flavorRow{}
	seen := map[string]bool{}
	for _, f := range all {
		r, err := flavorRowOf(f)
		if err != nil {
			return nil, err
		}
		if seen[r.ID] {
			return nil, fmt.Errorf("flavor %q listed twice: the pages loop", r.ID)
		}
		seen[r.ID] = true
		rows = append(rows, r)
	}
	return rows, nil
}

func flavorShowCmd(cloud *string) *cobra.Command {
	var asJSON bool
	c := &cobra.Command{
		Use:   "show ID",
		Short: "show one Nova flavor and its extra specs (read-only); exit 3 if it does not exist, 4 if the answer could not be read",
		Long: "Prints the same fields as list, then one line per extra spec, sorted by key, then their count.\n" +
			"ID is the flavor's id as printed by list, not its name.\n" +
			"The extra specs are a second request. If it fails or is refused, nothing is printed and the exit\n" +
			"status is 4: \"0 extra specs\" always means that the cloud answered and the flavor has none.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			if err := checkID("flavor", args[0]); err != nil {
				return err
			}
			return showFlavor(cmd.Context(), *cloud, args[0], asJSON, cmd.OutOrStdout())
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "print the flavor as a JSON object, its extra specs under \"extra_specs\"")
	return c
}

func showFlavor(ctx context.Context, cloud, id string, asJSON bool, w io.Writer) error {
	c, err := connectBounded(ctx, cloud)
	if err != nil {
		return unread("flavor %s of %q: %w", id, cloud, err)
	}
	f, err := flavors.Get(ctx, c.compute, id).Extract()
	if err != nil {
		if gophercloud.ResponseCodeIs(err, 404) {
			return &exitError{exitNotFound, fmt.Errorf("flavor %s not found: %w", id, err)}
		}
		return unread("flavor %s could not be read: %w", id, err)
	}
	// Extract gives nil and no error for a 200 answer without a "flavor" key
	// (the id "detail" reaches the listing).
	if f == nil {
		return unread("flavor %s: the answer holds no flavor", id)
	}
	r, err := flavorRowOf(*f)
	if err != nil {
		return unread("flavor %s: %w", id, err)
	}
	if r.ID != id {
		return unread("flavor %s: the answer is for flavor %q", id, r.ID)
	}
	specs, err := flavors.ListExtraSpecs(ctx, c.compute, id).Extract()
	if err != nil {
		return unread("the extra specs of flavor %s could not be read: %w", id, err)
	}
	// A flavor without extra specs answers {"extra_specs": {}}; a nil map is an
	// answer without that key.
	if specs == nil {
		return unread("flavor %s: the answer holds no extra specs", id)
	}
	if asJSON {
		return printJSON(w, struct {
			flavorRow
			ExtraSpecs map[string]string `json:"extra_specs"`
		}{r, specs})
	}
	r.line(w)
	for _, k := range slices.Sorted(maps.Keys(specs)) {
		fmt.Fprintf(w, "extra_spec %q=%q\n", k, specs[k])
	}
	fmt.Fprintf(w, "%d extra specs\n", len(specs))
	return nil
}
