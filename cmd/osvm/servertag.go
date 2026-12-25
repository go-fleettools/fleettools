package main

// Server tags: `osvm server list --tag` filters on them, `osvm server tag
// add|remove` writes them.
//
// Nova API reference, read 2026-12-24 (https://docs.openstack.org/api-ref/compute/):
// "List Servers" (`tags` and `tags-any`, new in version 2.26, on the non-admin whitelist; "Any
// filter key other than from whitelist will be silently ignored") and "Server
// tags" (PUT and DELETE /servers/{server_id}/tags/{tag}, available since 2.26).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/tags"
	"github.com/spf13/cobra"
)

// tagsVersion is the compute microversion that adds server tags: the listing
// shows them, filters on them and the tag calls exist from it on.
const tagsVersion = "2.26"

// maxTagRunes is Nova's bound on the length of one tag.
const maxTagRunes = 60

// validateTag refuses what Nova refuses (empty, over 60 characters, '/' or ','),
// and also what must never reach a URL path or a listing line: "." and ".."
// (DELETE /servers/{id}/tags/.. is, once the path is cleaned, DELETE of the
// server) and control characters.
func validateTag(t string) error {
	switch {
	case t == "":
		return errors.New("--tag must not be empty")
	case t == "." || t == "..":
		return fmt.Errorf("--tag %q is a path segment, not a tag", t)
	case !utf8.ValidString(t) || strings.IndexFunc(t, isControlRune) >= 0:
		return fmt.Errorf("--tag %q holds a control character or is not UTF-8", t)
	case strings.ContainsAny(t, "/,"):
		return fmt.Errorf("--tag %q: Nova allows neither '/' nor ',' in a tag", t)
	case utf8.RuneCountInString(t) > maxTagRunes:
		return fmt.Errorf("--tag %q is longer than %d characters", t, maxTagRunes)
	}
	return nil
}

// taggedCompute is the compute client at the microversion that knows tags.
func taggedCompute(c *clients) *gophercloud.ServiceClient {
	cc := *c.compute
	cc.Microversion = tagsVersion
	return &cc
}

// serverTags are the tags of a listed server, sorted.
func serverTags(s servers.Server) []string {
	if s.Tags == nil {
		return nil
	}
	t := slices.Clone(*s.Tags)
	slices.Sort(t)
	return t
}

// listTagged lists the servers carrying ALL of want (all servers when empty),
// or, with anyOf, at least one of them; Nova filters (`tags`, `tags-any`). A
// filter Nova does not know is ignored, not refused, so a listed server that
// does not match fails the listing instead of passing for a match.
func listTagged(ctx context.Context, c *clients, want []string, anyOf bool) ([]servers.Server, error) {
	opts := servers.ListOpts{Tags: strings.Join(want, ",")}
	if anyOf {
		opts = servers.ListOpts{TagsAny: strings.Join(want, ",")}
	}
	ss, err := collect(ctx, servers.List(taggedCompute(c), opts), servers.ExtractServers)
	if err != nil {
		return nil, err
	}
	for _, s := range ss {
		have := serverTags(s)
		if anyOf {
			if !slices.ContainsFunc(want, func(t string) bool { return slices.Contains(have, t) }) {
				return nil, fmt.Errorf("server %q (id=%q) was listed without any of the tags %q, compared exactly (case included): the cloud did not apply the filter, or matches tags more loosely; refusing the answer", s.Name, s.ID, want)
			}
			continue
		}
		for _, t := range want {
			if !slices.Contains(have, t) {
				return nil, fmt.Errorf("server %q (id=%q) was listed without the tag %q, compared exactly (case included): the cloud did not apply the filter, or matches tags more loosely; refusing the answer", s.Name, s.ID, t)
			}
		}
	}
	return ss, nil
}

// printServer writes the one line a listing gives each server.
func printServer(w io.Writer, s servers.Server) {
	var addrs []string
	for net, v := range s.Addresses {
		list, _ := v.([]any)
		for _, e := range list {
			if m, ok := e.(map[string]any); ok {
				addrs = append(addrs, fmt.Sprintf("%s:%v(%v)", net, m["addr"], m["OS-EXT-IPS:type"]))
			}
		}
	}
	slices.Sort(addrs)
	var sgs []string
	for _, g := range s.SecurityGroups {
		sgs = append(sgs, fmt.Sprint(g["name"]))
	}
	// Every field is the cloud's: none may carry a line break or an escape
	// into the listing and forge another server's line.
	fmt.Fprintf(w, "server %s id=%s status=%s keypair=%s secgroups=%s addrs=%s tags=%s\n", cleanText(s.Name), cleanText(s.ID), cleanText(s.Status), cleanText(s.KeyName), cleanText(strings.Join(sgs, ",")), cleanText(strings.Join(addrs, ",")), cleanText(strings.Join(serverTags(s), ",")))
}

// serverListCmd is `osvm server list`.
func serverListCmd(cloud *string) *cobra.Command {
	var want []string
	var anyOf bool
	c := &cobra.Command{
		Use:     "list",
		Short:   "list the project and its servers with their tags (read-only); --tag keeps the servers carrying every tag, or with --any at least one",
		Example: "  osvm --cloud NAME server list --tag web --tag db        # both tags\n  osvm --cloud NAME server list --any --tag web --tag db  # either tag",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			if anyOf && len(want) == 0 {
				return errors.New("--any needs at least one --tag")
			}
			for _, t := range want {
				if err := validateTag(t); err != nil {
					return err
				}
			}
			return listServers(cmd.Context(), *cloud, want, anyOf, cmd.OutOrStdout())
		},
	}
	// StringArray, not StringSlice: "a,b" is refused as one tag, never split.
	c.Flags().StringArrayVar(&want, "tag", nil, "list only the servers carrying this Nova tag; repeat for servers carrying ALL of the tags, or with --any at least one (filtered by the cloud, compute microversion 2.26; compared case included; Nova refuses a filter tag that is not a valid regular expression)")
	c.Flags().BoolVar(&anyOf, "any", false, "with --tag, list the servers carrying AT LEAST ONE of the tags (Nova tags-any) instead of all of them")
	return c
}

func listServers(ctx context.Context, cloud string, want []string, anyOf bool, w io.Writer) error {
	c, err := connect(ctx, cloud)
	if err != nil {
		return err
	}
	ss, err := listTagged(ctx, c, want, anyOf)
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "project:", cleanText(projectName(c.provider)))
	for _, s := range ss {
		printServer(w, s)
	}
	return nil
}

type tagOpts struct {
	ID, Server, Tag string
	Confirm         bool
}

// validate refuses the forms that could name more than one server.
func (o tagOpts) validate() error {
	if o.ID == "" || o.Server == "" {
		return errors.New("--id and --server are required: a server is tagged by its id AND its name")
	}
	if strings.ContainsAny(o.ID+o.Server, "*?[]") {
		return errors.New("--id and --server are exact: no wildcard")
	}
	if !serverIDPattern.MatchString(o.ID) {
		return fmt.Errorf("--id %q: a server id holds letters, digits, '-' and '_' only", o.ID)
	}
	return validateTag(o.Tag)
}

// serverTagCmd is `osvm server tag add|remove`.
func serverTagCmd(cloud *string) *cobra.Command {
	return resourceGroup("tag", "the Nova tags of one server: add, remove",
		tagVerb(&cobra.Command{Use: "add", Short: "add one tag to one server by id and name; dry run unless --confirm"}, cloud, false),
		tagVerb(&cobra.Command{Use: "remove", Short: "remove one tag from one server by id and name; dry run unless --confirm"}, cloud, true))
}

// tagVerb completes add or remove. Each call site writes its own Use, so that
// cmdshape can read the verb's name.
func tagVerb(c *cobra.Command, cloud *string, remove bool) *cobra.Command {
	var o tagOpts
	c.Args = cobra.NoArgs
	c.RunE = func(cmd *cobra.Command, _ []string) error {
		if *cloud == "" {
			return errors.New("--cloud is required")
		}
		if err := o.validate(); err != nil {
			return err
		}
		return tagServer(cmd.Context(), *cloud, o, remove, cmd.OutOrStdout())
	}
	f := c.Flags()
	f.StringVar(&o.ID, "id", "", "server id (exact, required)")
	f.StringVar(&o.Server, "server", "", "server name (exact, required, must match the id's server)")
	f.StringVar(&o.Tag, "tag", "", "the tag (required; at most 60 characters, no '/' or ',')")
	f.BoolVar(&o.Confirm, "confirm", false, "act; without it the plan is printed and nothing is sent")
	return c
}

func tagServer(ctx context.Context, cloud string, o tagOpts, remove bool, w io.Writer) error {
	c, err := connect(ctx, cloud)
	if err != nil {
		return err
	}
	ss, err := listTagged(ctx, c, nil, false)
	if err != nil {
		return err
	}
	var srv servers.Server
	found := false
	for _, s := range ss {
		if s.ID == o.ID {
			srv, found = s, true
		}
	}
	if !found {
		return fmt.Errorf("no server has id %q", o.ID)
	}
	if srv.Name != o.Server {
		return fmt.Errorf("server %s is named %q, not %q: refusing", o.ID, srv.Name, o.Server)
	}
	have := serverTags(srv)
	verb, past, prep := "add", "added", "to"
	if remove {
		verb, past, prep = "remove", "removed", "from"
	}
	// present != remove: already there for an add, already gone for a remove.
	if slices.Contains(have, o.Tag) != remove {
		fmt.Fprintf(w, "nothing to do: server %s id=%s tags=%s\n", srv.Name, srv.ID, cleanText(strings.Join(have, ",")))
		return nil
	}
	fmt.Fprintf(w, "plan: %s tag %q %s server %s id=%s status=%s tags=%s\n", verb, o.Tag, prep, srv.Name, srv.ID, srv.Status, cleanText(strings.Join(have, ",")))
	if !o.Confirm {
		fmt.Fprintln(w, "dry run: nothing sent; pass --confirm to act")
		return nil
	}
	// gophercloud joins the tag into the URL as it is: escape it here.
	seg := url.PathEscape(o.Tag)
	if remove {
		err = tags.Delete(ctx, taggedCompute(c), srv.ID, seg).ExtractErr()
	} else {
		err = tags.Add(ctx, taggedCompute(c), srv.ID, seg).ExtractErr()
	}
	if err != nil {
		return fmt.Errorf("%s tag on %s (Nova answers 409 unless the server is ACTIVE, PAUSED, SUSPENDED or SHUTOFF): %w", verb, srv.Name, err)
	}
	fmt.Fprintf(w, "tag %s: %q %s server %s id=%s\n", past, o.Tag, prep, srv.Name, srv.ID)
	return nil
}
