// Command winexec is a `go test -exec` runner: it copies the test binary and
// the package's testdata to a fresh directory on a Windows host over SSH,
// runs the test there, streams its output, and removes the directory.
//
// Every infrastructure failure exits with a sysexits status (64-78) and one
// stderr line starting "winexec: no verdict:". Only the test's own status is
// returned as is, and only when the remote process ran and reported it.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/go-fleettools/fleettools/internal/fleet"
)

var osExit = os.Exit

// stopSignals end the run like a timeout: the remote process is killed and its
// directory removed. SIGQUIT is what `go test` sends its -exec wrapper at
// -timeout plus one minute, before winexec's own --timeout can expire.
var stopSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGQUIT}

// refusedFlags write files on the remote host that would never come back.
var refusedFlags = []string{
	"-test.gocoverdir", "-test.outputdir", "-test.cpuprofile", "-test.memprofile",
	"-test.blockprofile", "-test.mutexprofile", "-test.trace", "-test.coverprofile",
	"-test.fuzzcachedir",
}

// filterArgs drops -test.testlogfile (a local path, only for the go command's
// cache) and refuses flags that produce files.
func filterArgs(args []string) ([]string, error) {
	out := make([]string, 0, len(args))

	for _, a := range args {
		name, _, _ := strings.Cut(a, "=")
		name = strings.TrimPrefix(name, "-")
		name = "-" + strings.TrimPrefix(name, "-")

		if name == "-test.testlogfile" {
			continue
		}

		for _, r := range refusedFlags {
			if name == r {
				return nil, fail(ExUsage, "%s writes a file on the Windows host that cannot be fetched back: not supported", r)
			}
		}

		out = append(out, a)
	}

	return out, nil
}

// RootCmd builds the command; tests drive it with SetArgs, SetOut, SetErr.
func RootCmd() *cobra.Command {
	var o Options

	cmd := &cobra.Command{
		Use:   "winexec [flags] <test binary> [test flags...]",
		Short: "go test -exec runner: run a Windows test binary on a Windows host over SSH",
		Long: `winexec copies the test binary and ./testdata to a fresh random directory on
a Windows host over SSH, runs the test there with the arguments given after
the binary (unchanged), streams stdout and stderr, and removes the directory
afterwards, also after a failure, a timeout or an interrupt.

Key authentication only; the host key is always checked against known_hosts.
The default host is loopback; another host needs --allow-remote-host.
The remote default shell must be cmd.exe or PowerShell (the scripts are sent
as a base64 PowerShell -EncodedCommand); bash or WSL as the default shell is
not supported.

Exit status: the test's own status when it really ran and reported it (a
status outside 0-255 is reported as 1, with the real value on stderr).
Anything else is a sysexits status, never 0 or 1:
  64 usage or refused host    65 testdata refused or too large
  66 binary unreadable        69 host unreachable
  70 internal                 74 copy failed or connection lost
  75 timeout or interrupt     76 no status received
  77 host key or auth refused 78 identity or known_hosts unreadable
A test that itself exits with 64-78 is named as such on stderr.`,
		Args:          cobra.MinimumNArgs(1),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), stopSignals...)
			defer stop()

			targs, err := filterArgs(args[1:])
			if err != nil {
				return err
			}

			code, err := Run(ctx, o, args[0], targs, cmd.OutOrStdout(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}

			if code != 0 {
				return &testStatus{code}
			}

			return nil
		},
	}

	f := cmd.Flags()
	f.SetInterspersed(false)
	f.StringVar(&o.Host, "host", "127.0.0.1", "SSH host (loopback unless --allow-remote-host)")
	f.IntVar(&o.Port, "port", 22, "SSH port")
	f.StringVar(&o.User, "user", "", "SSH user (required)")
	f.StringVar(&o.Identity, "identity", "", "private key file, not encrypted (required; key authentication only)")
	f.StringVar(&o.KnownHosts, "known-hosts", "", "known_hosts file (default ~/.ssh/known_hosts); host key checking cannot be turned off")
	f.BoolVar(&o.AllowRemote, "allow-remote-host", false, "allow a host that is not loopback")
	f.StringVar(&o.Testdata, "testdata", "testdata", "testdata directory to copy, relative to the working directory")
	f.DurationVar(&o.Timeout, "timeout", 15*time.Minute, "bound on the whole run, copy included; the remote process is killed when it expires")
	f.Int64Var(&o.MaxBytes, "max-bytes", defaultMaxBytes, "most bytes copied (binary plus testdata)")
	f.IntVar(&o.MaxFiles, "max-files", defaultMaxFiles, "most files copied")

	return cmd
}

// testStatus carries the test's own exit status out of RunE.
type testStatus struct{ code int }

func (t *testStatus) Error() string { return fmt.Sprintf("the test exited with status %d", t.code) }

// exit maps the error of a run to a status, writing the stderr line.
func exit(err error, stderr io.Writer) int {
	if err == nil {
		return 0
	}

	if t, ok := err.(*testStatus); ok {
		return t.code
	}

	if f, ok := err.(*Failure); ok {
		fmt.Fprintf(stderr, "winexec: no verdict: %s\n", f.Reason)

		return f.Code
	}

	// A cobra error (unknown flag, no binary): a usage error.
	fmt.Fprintf(stderr, "winexec: no verdict: %v\n", err)

	return ExUsage
}

func main() {
	fleet.WarnIfStale(os.Stderr)

	cmd := RootCmd()
	err := cmd.ExecuteContext(context.Background())
	osExit(exit(err, os.Stderr))
}
