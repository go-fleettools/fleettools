package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"

	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/spf13/cobra"
)

// consoleCmd prints the tail of a server's Nova console log (read-only): the
// only way to see a guest that has no cloud-init and answers nothing on the
// network, such as a freshly built OpenBSD image.
func consoleCmd(cloud *string) *cobra.Command {
	var server string
	var lines int
	c := &cobra.Command{
		Use:   "console",
		Short: "print the last lines of a server's Nova console log (read-only)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			if server == "" {
				return errors.New("--server is required")
			}
			if lines < 1 || lines > 10000 {
				return errors.New("--lines must be 1..10000")
			}
			return consoleLog(cmd.Context(), *cloud, server, lines, cmd.OutOrStdout())
		},
	}
	c.Flags().StringVar(&server, "server", "", "server name (exact)")
	c.Flags().IntVar(&lines, "lines", 100, "how many trailing lines to print")
	return c
}

func consoleLog(ctx context.Context, cloud, server string, lines int, w io.Writer) error {
	c, err := connect(ctx, cloud)
	if err != nil {
		return err
	}
	ss, err := collect(ctx, servers.List(c.compute, servers.ListOpts{}), servers.ExtractServers)
	if err != nil {
		return err
	}
	var hit []servers.Server
	for _, s := range ss {
		if s.Name == server {
			hit = append(hit, s)
		}
	}
	if len(hit) != 1 {
		return fmt.Errorf("server %q: want exactly one, got %d", server, len(hit))
	}
	out, err := servers.ShowConsoleOutput(ctx, c.compute, hit[0].ID, servers.ShowConsoleOutputOpts{Length: lines}).Extract()
	if err != nil {
		return fmt.Errorf("console log of %s: %w", server, err)
	}
	fmt.Fprint(w, consoleText(out))
	return nil
}

// consoleText escapes what the guest wrote, line by line: guestText takes the
// control characters and "##[", and leaves to its caller a leading "::", the
// other spelling of a runner command, which loses its first colon here.
func consoleText(out string) string {
	lines := strings.Split(strings.TrimRight(out, "\r\n"), "\n")
	for i, l := range lines {
		l = guestText(strings.TrimRight(l, "\r"))
		// The runner trims leading white space before it looks for "::".
		if rest := strings.TrimLeftFunc(l, unicode.IsSpace); strings.HasPrefix(rest, "::") {
			l = l[:len(l)-len(rest)] + `\u003a` + rest[1:]
		}
		lines[i] = l
	}
	return strings.Join(lines, "\n") + "\n"
}
