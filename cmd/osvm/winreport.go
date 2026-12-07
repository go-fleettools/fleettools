package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/image/v2/images"
	"github.com/spf13/cobra"
)

// The report a throwaway clone prints on its serial console. Everything that
// crosses from the guest is bounded and restricted here, in Go: a guest is not
// trusted with the host's terminal.
const (
	reportLinePrefix = "OSVM-REPORT "
	reportEndMark    = "OSVM-REPORT-END"
	reportMaxKeys    = 40
	reportMaxValue   = 120
)

var (
	reportKeyRE   = regexp.MustCompile(`^[a-z0-9_]{1,40}$`)
	reportValueRE = regexp.MustCompile(`^[A-Za-z0-9 ._:/+=-]*$`)
)

// reportParser collects the OSVM-REPORT key=value lines of a console; the last
// value of a repeated key wins (a console read can repeat a line).
type reportParser struct {
	kv map[string]string
}

func newReportParser() *reportParser { return &reportParser{kv: map[string]string{}} }

// feed consumes one console line. It reports done at the end marker and refuses
// a bad key, an oversize or out-of-alphabet value, or a 41st key.
func (p *reportParser) feed(line string) (bool, error) {
	if strings.Contains(line, reportEndMark) {
		return true, nil
	}
	i := strings.Index(line, reportLinePrefix)
	if i < 0 {
		return false, nil
	}
	rest := strings.TrimSpace(line[i+len(reportLinePrefix):])
	k, v, ok := strings.Cut(rest, "=")
	if !ok {
		return false, fmt.Errorf("report line without '=': %q", rest)
	}
	if !reportKeyRE.MatchString(k) {
		return false, fmt.Errorf("report key %q is not [a-z0-9_]{1,40}", k)
	}
	if len(v) > reportMaxValue {
		return false, fmt.Errorf("report value of %q is %d characters, over %d", k, len(v), reportMaxValue)
	}
	if !reportValueRE.MatchString(v) {
		return false, fmt.Errorf("report value of %q has a character outside [A-Za-z0-9 ._:/+=-]", k)
	}
	if _, seen := p.kv[k]; !seen && len(p.kv) >= reportMaxKeys {
		return false, fmt.Errorf("more than %d report keys", reportMaxKeys)
	}
	p.kv[k] = v
	return false, nil
}

// lines renders the report, sorted by key.
func (p *reportParser) lines() []string {
	ks := make([]string, 0, len(p.kv))
	for k := range p.kv {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	out := make([]string, 0, len(ks))
	for _, k := range ks {
		out = append(out, k+"="+p.kv[k])
	}
	return out
}

// reportUserData is the userdata of the report clone. cloudbase-init runs it as
// PowerShell (#ps1_sysnative header line). It reads timestamps, counts and two
// hashes only: never the content of a log, the cloudbase-init configuration or
// the userdata itself, which can hold secrets. Every value is cut to the
// alphabet and length the host accepts; the guest then powers itself off.
func reportUserData() []byte {
	return []byte(`#ps1_sysnative
function R($k, $v) {
    $v = ([string]$v) -replace '[^A-Za-z0-9 ._:/+=-]', '_'
    if ($v.Length -gt 120) { $v = $v.Substring(0, 120) }
    try { cmd.exe /c ('>\\.\COM1 echo OSVM-REPORT ' + $k + '=' + $v) | Out-Null } catch { }
}
function Stamp($line) { [regex]::Match([string]$line, '^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d').Value }
function Span($name, $path) {
    if (-not (Test-Path $path)) { R ($name + '_first') 'absent'; return }
    $f = Get-Content $path -TotalCount 60 -ErrorAction SilentlyContinue | ForEach-Object { Stamp $_ } | Where-Object { $_ } | Select-Object -First 1
    $l = Get-Content $path -Tail 60 -ErrorAction SilentlyContinue | ForEach-Object { Stamp $_ } | Where-Object { $_ } | Select-Object -Last 1
    R ($name + '_first') $f
    R ($name + '_last') $l
}
function Digest($s) {
    $b = [Text.Encoding]::UTF8.GetBytes([string]$s)
    $h = [Security.Cryptography.SHA256]::Create().ComputeHash($b)
    (($h | Select-Object -First 6 | ForEach-Object { $_.ToString('x2') }) -join '')
}
try {
    Span 'panther' 'C:\Windows\Panther\setupact.log'
    Span 'unattendgc' 'C:\Windows\Panther\UnattendGC\setupact.log'
    Span 'cloudbase' 'C:\Program Files\Cloudbase Solutions\Cloudbase-Init\log\cloudbase-init.log'
    $sa = 'C:\Windows\INF\setupapi.dev.log'
    if (Test-Path $sa) { R 'device_installs' (@(Select-String -Path $sa -Pattern '^>>>  \[Device Install').Count) }
    $ev = @(Get-WinEvent -FilterHashtable @{ LogName = 'System'; Id = 6005 } -ErrorAction SilentlyContinue)
    R 'boot_events' $ev.Count
    if ($ev.Count -gt 0) { R 'last_boot_event' ($ev[0].TimeCreated.ToString('yyyy-MM-dd HH:mm:ss')) }
    $os = Get-CimInstance Win32_OperatingSystem
    R 'uptime_s' ([int]((Get-Date) - $os.LastBootUpTime).TotalSeconds)
    R 'machine_guid_sha256' (Digest (Get-ItemPropertyValue 'HKLM:\SOFTWARE\Microsoft\Cryptography' 'MachineGuid'))
    $u = Get-LocalUser | Select-Object -First 1
    if ($u) { R 'machine_sid_sha256' (Digest $u.SID.AccountDomainSid.Value) }
} catch { R 'collect_error' ($_.Exception.GetType().Name) }
cmd.exe /c '>\\.\COM1 echo OSVM-REPORT-END' | Out-Null
Stop-Computer -Force
`)
}

func windowsBootReportCmd(cloud *string) *cobra.Command {
	var image, network, group, flavor string
	var timeout time.Duration
	c := &cobra.Command{
		Use:   "windows-boot-report",
		Short: "boot a throwaway clone of a Windows image and print where its first boot spent its time",
		Long: `Boots one clone of --image from a fresh volume on --network, with userdata that
prints a bounded report on the serial console and powers the clone off, then
deletes the clone and its volume. Prints the host-stamped milestones (volume
available, server created, status changes, clone-* markers, report end) and the
guest's report, sorted: first and last timestamps of the Panther, UnattendGC and
cloudbase-init logs, the number of device installs, the System log's boot count,
the uptime and sha256 prefixes of the MachineGuid and machine SID (two clones
of one image must differ). It reads timestamps and counts, never the content of a
log, of the cloudbase-init configuration or of the userdata.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			if image == "" || network == "" || group == "" {
				return errors.New("--image, --network and --security-group are required")
			}
			if timeout <= 0 {
				return errors.New("--timeout must be positive")
			}
			return windowsBootReport(cmd.Context(), *cloud, image, network, group, flavor, timeout, cmd.OutOrStdout())
		},
	}
	f := c.Flags()
	f.StringVar(&image, "image", "", "image name or id to clone")
	f.StringVar(&network, "network", "", "network the clone boots on")
	f.StringVar(&group, "security-group", "", "existing security group of the clone")
	f.StringVar(&flavor, "flavor", "", "flavor (default: smallest with 8 GB RAM and an 80 GB root disk)")
	f.DurationVar(&timeout, "timeout", 40*time.Minute, "bound on the whole report")
	return c
}

func windowsBootReport(ctx context.Context, cloud, image, network, group, flavor string, timeout time.Duration, w io.Writer) error {
	c, err := connect(ctx, cloud)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	env, err := resolveCloneEnv(ctx, c, network, group, flavor)
	if err != nil {
		return err
	}
	id, err := reportImageID(ctx, c, image)
	if err != nil {
		return err
	}
	start := volNow()
	at := func() string { return stamp(volNow().Sub(start)) }
	p := newReportParser()
	seq := &markerSeq{want: cloneGateMarkers}
	err = runClone(ctx, c, env, id, "osvm-boot-report", reportUserData(), w,
		func(m string) { fmt.Fprintf(w, "%s  %s\n", at(), m) },
		func(l string) (bool, error) {
			before := seq.next
			seq.feed(l)
			if seq.next != before {
				fmt.Fprintf(w, "%s  marker %s\n", at(), seq.want[before])
			}
			done, err := p.feed(l)
			if done {
				fmt.Fprintf(w, "%s  report end\n", at())
			}
			return done, err
		})
	switch {
	case err == nil:
	case errors.Is(err, errServerShutoff):
		return errors.New("the clone powered off before it printed " + reportEndMark)
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil:
		return fmt.Errorf("no %s on the clone's console after %s", reportEndMark, timeout)
	default:
		return err
	}
	fmt.Fprintln(w, "report:")
	for _, l := range p.lines() {
		fmt.Fprintln(w, "  "+l)
	}
	return nil
}

// reportImageID resolves an image given by name or by id to its id.
func reportImageID(ctx context.Context, c *clients, nameOrID string) (string, error) {
	have, err := collect(ctx, images.List(c.image, images.ListOpts{Name: nameOrID}), images.ExtractImages)
	if err != nil {
		return "", err
	}
	switch len(have) {
	case 1:
		return have[0].ID, nil
	case 0:
		img, err := images.Get(ctx, c.image, nameOrID).Extract()
		if err != nil {
			return "", fmt.Errorf("image %q: no image of that name, and not an id: %w", nameOrID, err)
		}
		return img.ID, nil
	}
	return "", fmt.Errorf("image %q: %d images carry that name; pass the id", nameOrID, len(have))
}
