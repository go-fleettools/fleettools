package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/go-fleettools/fleettools/internal/fleet"
	"github.com/spf13/cobra"
)

var osExit = os.Exit

// RootCmd returns the command, `go test -exec 'tamagoexec [flags]'` runs the
// test binary it is given as first argument, the remaining arguments (the
// `-test.*` flags) are refused unless they change nothing the guest does: a
// bare-metal binary has no command line.
func RootCmd() *cobra.Command {
	opts := Options{QEMU: "qemu-system-aarch64"}

	var on []string

	cmd := &cobra.Command{
		Use:   "tamagoexec [flags] <test binary> [test flags...]",
		Short: "Run a GOOS=tamago test binary under QEMU, for go test -exec",
		Long: `Boots a GOOS=tamago test binary under QEMU and maps its result to an exit
status: 0 after a PASS line, 1 after a FAIL line, 2 after a panic or an
exception, 3 if QEMU ends with no verdict, 124 on timeout.

The guest has no command line: -test.run, -test.v, -test.count and the like
are refused, and GOFLAGS=-count=1 is no way around it (go test forwards it as
-test.count=1): drop the flag and use go clean -testcache to defeat the test
cache. -test.gocoverdir is refused too (no coverage profile can leave the guest). -test.timeout
is accepted and not forwarded: go test always passes its 10m default, the bound
is --timeout of this runner.

--el2 boots the guest at EL2 (QEMU virtualization=on); the default is EL1.
--require-line 'LINE' (repeatable) demands that the guest print LINE, as a whole
line, before its PASS: without it the run exits 1. The suite cannot be narrowed
with -test.run, so a test prints a sentinel and the runner proves it ran.

The guest console is the serial port of the machine, its output is copied to
standard output. --on performs an action when the guest prints a marker:

  --on 'rx ready=send:hello\n'   write to the guest serial console
  --on 'break now=break'         send a serial break`,
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkTestArgs(args[1:]); err != nil {
				return err
			}

			for _, s := range on {
				a, err := ParseAction(s)
				if err != nil {
					return err
				}

				opts.Actions = append(opts.Actions, a)
			}

			// one run per CPU model, the first failure is the verdict:
			// what a test asserts may depend on the CPU (FEAT_RNG)
			for _, cpu := range strings.Split(opts.CPU, ",") {
				o := opts
				o.CPU = cpu

				code, err := Run(cmd.Context(), o, args[0], cmd.OutOrStdout())
				if err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "tamagoexec: -cpu %s: %v\n", cpu, err)
				}

				if code != ExitPass {
					osExit(code)

					return nil
				}
			}

			return nil
		},
	}

	// the test flags follow the binary and are not ours
	cmd.Flags().SetInterspersed(false)

	f := cmd.Flags()
	f.StringVar(&opts.QEMU, "qemu", opts.QEMU, "QEMU system emulator")
	f.StringVar(&opts.Machine, "machine", "virt,gic-version=3", "QEMU -machine")
	f.StringVar(&opts.CPU, "cpu", "cortex-a72", "QEMU -cpu, a comma separated list runs the binary once per model")
	f.BoolVar(&opts.EL2, "el2", false, "boot the guest at EL2 (adds virtualization=on to -machine)")
	f.StringArrayVar(&opts.Require, "require-line", nil, "whole line the guest must print before PASS, else exit 1 (repeatable): proves a test ran")
	f.StringVar(&opts.Memory, "mem", "512M", "QEMU -m")
	f.DurationVar(&opts.Timeout, "timeout", 60*time.Second, "bound on the whole run")
	f.StringArrayVar(&on, "on", nil, "marker=send:text or marker=break, performed when the guest prints marker")
	f.StringArrayVar(&opts.Extra, "qemu-arg", nil, "further QEMU argument (repeatable)")

	return cmd
}

// checkTestArgs refuses the arguments a bare-metal binary cannot receive: it
// has no command line, so -test.run, -test.v, -test.count... would be dropped
// and the run would not be the one asked for. `go test` itself passes the
// few flags below, which change nothing the guest does.
//
// -test.timeout is accepted but NOT forwarded: `go test` always passes its
// 10m default, so a user value cannot be told apart, the bound that applies is
// this runner's --timeout. -test.gocoverdir is refused: the guest cannot write
// the profile to the host, the coverage would silently come out empty.
func checkTestArgs(args []string) error {
	for _, a := range args {
		switch {
		case strings.HasPrefix(a, "-test.gocoverdir="):
			return fmt.Errorf("cannot pass %q to the guest: a bare-metal test binary cannot write a coverage profile to the host, drop -cover and -coverprofile", a)
		case a == "-test.paniconexit0",
			strings.HasPrefix(a, "-test.timeout="),
			strings.HasPrefix(a, "-test.testlogfile="):
		default:
			return fmt.Errorf("cannot pass %q to the guest: a bare-metal test binary has no command line (the whole suite runs); drop -run, -v, -count and the like (GOFLAGS=-count=1 does not apply either: go test forwards it as -test.count=1)", a)
		}
	}

	return nil
}

func main() {
	fleet.WarnIfStale(os.Stderr)

	if err := RootCmd().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "tamagoexec:", err)
		osExit(1)
	}
}
