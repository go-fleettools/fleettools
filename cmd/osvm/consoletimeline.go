package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/spf13/cobra"
)

// The console of a guest is untrusted text (a Windows machine under
// construction prints whatever its scripts and firmware print), so every line
// is sanitised and the follow is bounded in lines.
const (
	consoleLineRunes = 400
	consoleWindow    = 2000   // lines asked of Nova per read
	consoleMaxLines  = 100000 // lines one follow will deliver before it refuses
)

// errServerShutoff is returned by followConsole once the server is SHUTOFF and
// its console has been read one last time: the caller decides whether that is
// the expected end.
var errServerShutoff = errors.New("server is SHUTOFF")

// sanitizeConsoleLine removes control characters (ESC, CR, NUL, C1) so a guest
// cannot repaint the operator's terminal, turns tabs into spaces, trims, and
// cuts the line at consoleLineRunes runes.
func sanitizeConsoleLine(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		switch {
		case r == '\t':
			r = ' '
		case r < 0x20, r == 0x7f, r >= 0x80 && r < 0xa0, r == 0xfffd:
			continue
		}
		b.WriteRune(r)
		if n++; n >= consoleLineRunes {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

// consoleLines splits a console snapshot into sanitised, non-empty lines.
func consoleLines(console string) []string {
	var out []string
	for _, l := range strings.Split(console, "\n") {
		if l = sanitizeConsoleLine(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// newLines returns the lines of cur that prev did not already hold. Nova's
// console is a ring buffer, so the window slides: the new part is what follows
// the longest suffix of prev that is also a prefix of cur. A snapshot sharing
// nothing with the previous one (the window slid past all of it) is all new.
func newLines(prev, cur []string) []string {
	max := len(prev)
	if len(cur) < max {
		max = len(cur)
	}
	for k := max; k > 0; k-- {
		if equalLines(prev[len(prev)-k:], cur[:k]) {
			return cur[k:]
		}
	}
	return cur
}

func equalLines(a, b []string) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// findServer resolves a name or an id to exactly one server.
func findServer(ctx context.Context, c *clients, nameOrID string) (*servers.Server, error) {
	ss, err := collect(ctx, servers.List(c.compute, servers.ListOpts{}), servers.ExtractServers)
	if err != nil {
		return nil, err
	}
	var hit []servers.Server
	for _, s := range ss {
		if s.Name == nameOrID || s.ID == nameOrID {
			hit = append(hit, s)
		}
	}
	if len(hit) != 1 {
		return nil, fmt.Errorf("server %q: want exactly one, got %d", nameOrID, len(hit))
	}
	return &hit[0], nil
}

// followConsole polls a server's status and console every interval, calling
// onStatus on each status change and onLine on each new console line, until
// onLine returns true (nil), the server is ERROR (an error) or SHUTOFF
// (errServerShutoff, after one last console read), or ctx ends (its error).
func followConsole(ctx context.Context, c *clients, id string, interval time.Duration,
	onStatus func(status string), onLine func(line string) (bool, error)) error {
	var prev []string
	last, delivered := "", 0
	for {
		got, err := servers.Get(ctx, c.compute, id).Extract()
		if err != nil {
			return fmt.Errorf("server status: %w", err)
		}
		if got.Status != last {
			last = got.Status
			if onStatus != nil {
				onStatus(got.Status)
			}
		}
		if got.Status == "ERROR" {
			return fmt.Errorf("server ended in status ERROR: %s (code %d)", got.Fault.Message, got.Fault.Code)
		}
		// a failed read is retried at the next poll: the console is not there yet
		if out, cerr := servers.ShowConsoleOutput(ctx, c.compute, id, servers.ShowConsoleOutputOpts{Length: consoleWindow}).Extract(); cerr == nil {
			cur := consoleLines(out)
			fresh := newLines(prev, cur)
			prev = cur
			for _, l := range fresh {
				if delivered++; delivered > consoleMaxLines {
					return fmt.Errorf("console follow stopped: more than %d lines", consoleMaxLines)
				}
				done, err := onLine(l)
				if err != nil || done {
					return err
				}
			}
		}
		if got.Status == "SHUTOFF" {
			return errServerShutoff
		}
		if err := volSleep(ctx, interval); err != nil {
			return err
		}
	}
}

// stamp renders an elapsed time as t+MM:SS.
func stamp(d time.Duration) string {
	s := int(d / time.Second)
	if s < 0 {
		s = 0
	}
	return fmt.Sprintf("t+%02d:%02d", s/60, s%60)
}

func consoleTimelineCmd(cloud *string) *cobra.Command {
	var server, until string
	var timeout, interval time.Duration
	c := &cobra.Command{
		Use:   "console-timeline",
		Short: "follow a server's Nova console log and print each new line with the time it appeared (read-only)",
		Long: `Polls the server's status and console log and prints "t+MM:SS  line" for each new
console line and "t+MM:SS  [status X]" for each status change; t+ counts from the
start of this command (the host's clock, not the guest's). Control characters are
stripped and lines cut at 400 characters. Ends at SHUTOFF, at --timeout, or when
a line matches --until (exit 0; with --until a timeout or a shutoff before the
match is an error).`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			if server == "" {
				return errors.New("--server is required")
			}
			if interval <= 0 || timeout <= 0 {
				return errors.New("--interval and --timeout must be positive")
			}
			var re *regexp.Regexp
			if until != "" {
				var err error
				if re, err = regexp.Compile(until); err != nil {
					return fmt.Errorf("--until: %w", err)
				}
			}
			return consoleTimeline(cmd.Context(), *cloud, server, re, timeout, interval, cmd.OutOrStdout())
		},
	}
	c.Flags().StringVar(&server, "server", "", "server name or id")
	c.Flags().StringVar(&until, "until", "", "stop (exit 0) at the first console line matching this regular expression")
	c.Flags().DurationVar(&timeout, "timeout", 30*time.Minute, "stop following after this long")
	c.Flags().DurationVar(&interval, "interval", 10*time.Second, "time between two reads")
	return c
}

func consoleTimeline(ctx context.Context, cloud, server string, until *regexp.Regexp, timeout, interval time.Duration, w io.Writer) error {
	c, err := connect(ctx, cloud)
	if err != nil {
		return err
	}
	s, err := findServer(ctx, c, server)
	if err != nil {
		return err
	}
	start := volNow()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	at := func() string { return stamp(volNow().Sub(start)) }
	err = followConsole(ctx, c, s.ID, interval,
		func(st string) { fmt.Fprintf(w, "%s  [status %s]\n", at(), st) },
		func(l string) (bool, error) {
			fmt.Fprintf(w, "%s  %s\n", at(), l)
			return until != nil && until.MatchString(l), nil
		})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errServerShutoff):
		if until != nil {
			return fmt.Errorf("server %s shut off before a line matched --until", server)
		}
		return nil
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil:
		if until != nil {
			return fmt.Errorf("--timeout %s elapsed before a line matched --until", timeout)
		}
		return nil
	}
	return err
}
