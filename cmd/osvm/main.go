// Command osvm inspects an OpenStack project and boots a small test VM on its
// private network, from a clouds.yaml entry. It never prints a credential: the
// entry is read by gophercloud's clientconfig and only the project name and
// resource names reach the output.
//
//	osvm --cloud NAME inventory
//	osvm --cloud NAME server list [--tag T]... [--any]
//	osvm --cloud NAME server tag add|remove --id ID --server NAME --tag T [--confirm]
//	osvm --cloud NAME create --name N --network NET --pubkey-file F.pub [--image-match debian-13] [--ssh-from CIDR]
//
// create refuses a world-open CIDR and never opens Kerberos (88) or SMB (445):
// the only rule it adds is TCP 22 from --ssh-from.
//
//	osvm --cloud NAME allow --group G --from H/32 --port P... [--create-group] [--allow-shared]
//	osvm --cloud NAME attach --group G --server NAME
//	osvm --cloud NAME revoke --group G --from H/32 --port P...
//	osvm --cloud NAME rules --group G
//
// create works on a shared public network as on a private one (the network is
// found by name; no floating IP is needed). --sg-name names its dedicated
// group and --volume-gb creates and attaches a data volume. allow takes its
// sources from one --from /32, or from --from-json-url/--json-key (for GitHub
// webhooks: https://api.github.com/meta and hooks), refusing a world-open prefix.
//
//	osvm --cloud NAME delete --id ID --name N [--with-volumes] [--with-group] [--confirm]
//
// delete removes one server designated by its id AND its exact name (a mismatch,
// a wildcard or an absent flag is refused); without --confirm it prints the plan
// and deletes nothing. --with-group deletes only the security group create made
// for that server (recorded in its metadata); any other group is kept.
//
// allow refuses a group that more than one server carries unless --allow-shared
// is given: a rule there opens every one of them.
//
//	osvm --cloud NAME bucket list|show|create|delete [--name B] [--recursive] [--confirm]
//	osvm --cloud NAME object list|put|get|delete --bucket B [--name O] [--file F]
//	osvm --cloud NAME s3key list|create|delete [--out F] [--access ID]
//
// Buckets and objects go through the Swift API of the object store (Ceph RADOS
// Gateway, which shows the same buckets through S3); s3key makes the keys an S3
// client needs and never prints a secret.
//
//	osvm --cloud NAME backup --server-id ID --server-name N --manifest FILE [--confirm] [--wait]
//	osvm --cloud NAME restore --manifest FILE [--any-ip] [--without-volume ID]... [--confirm] [--wait]
//
// backup frees a server's quota where shelving does not: it writes a manifest
// (flavor, keypair, groups, networks and fixed IPs, metadata, volumes, root
// image), keeps the root disk as an image, and only then deletes the server,
// keeping its volumes; restore boots it again from the manifest. Both are dry
// runs without --confirm and print the project's cores and ram in use before
// and after.
//
// References (read 2026-11-22):
//
//	https://pkg.go.dev/github.com/gophercloud/utils/v2/openstack/clientconfig  clouds.yaml loading
//	https://docs.openstack.org/api-ref/compute/                                 servers, flavors, keypairs
//	https://docs.openstack.org/api-ref/network/v2/                              networks, security groups, floating IPs
package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/go-fleettools/fleettools/internal/fleet"
	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack"
	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumes"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/flavors"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/keypairs"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/volumeattach"
	"github.com/gophercloud/gophercloud/v2/openstack/identity/v3/tokens"
	"github.com/gophercloud/gophercloud/v2/openstack/image/v2/images"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/layer3/floatingips"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/security/groups"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/security/rules"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/networks"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/ports"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/subnets"
	"github.com/gophercloud/gophercloud/v2/pagination"
	"github.com/gophercloud/utils/v2/openstack/clientconfig"
	"github.com/spf13/cobra"
)

var osExit = os.Exit

func main() {
	fleet.WarnIfStale(os.Stderr)
	ctx, stop := notifyContext()
	err := RootCmd().ExecuteContext(ctx)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "osvm:", cleanText(quietMessage(err.Error())))
		osExit(exitCodeOf(err))
	}
}

// exitError carries a specific exit status (3 not found, 4 unread) through
// cobra's error return; every other error exits 1.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

func exitCodeOf(err error) int {
	var ee *exitError
	if errors.As(err, &ee) {
		return ee.code
	}
	return 1
}

// notifyContext is cancelled by Ctrl-C (SIGINT) or SIGTERM, so a wait in
// progress ends through its cancel path instead of the process dying with the
// operation half-reported.
func notifyContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// RootCmd builds the command tree.
func RootCmd() *cobra.Command {
	var cloud string
	root := &cobra.Command{
		Use:           "osvm",
		Short:         "inspect an OpenStack project and boot a private-network test VM",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.PersistentFlags().StringVar(&cloud, "cloud", "", "clouds.yaml entry (required)")

	root.AddCommand(&cobra.Command{
		Use:   "inventory",
		Short: "list project, servers, networks, floating IPs, keypairs, flavors, images (read-only)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cloud == "" {
				return errors.New("--cloud is required")
			}
			return inventory(cmd.Context(), cloud, cmd.OutOrStdout())
		},
	})

	root.AddCommand(&cobra.Command{
		Use:   "clouds",
		Short: "list the clouds.yaml entry names (names only, no values)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			m, err := clientconfig.LoadCloudsYAML()
			if err != nil {
				return err
			}
			names := make([]string, 0, len(m))
			for n := range m {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				fmt.Fprintln(cmd.OutOrStdout(), n)
			}
			return nil
		},
	})

	// The verbs of the resource groups (osvm <noun> <verb>) are collected here
	// and registered once, below.
	var secgroupVerbs, serverVerbs []*cobra.Command

	var a allowOpts
	allow := &cobra.Command{
		Use:   "allow",
		Short: "add TCP ingress rules to an existing security group, from one host (/32) only",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cloud == "" {
				return errors.New("--cloud is required")
			}
			if err := a.validate(); err != nil {
				return err
			}
			return allowRules(cmd.Context(), cloud, a, cmd.OutOrStdout())
		},
	}
	allow.Flags().StringVar(&a.Group, "group", "", "security group name (must match exactly one)")
	allow.Flags().StringVar(&a.From, "from", "", "source host as a /32 (required)")
	allow.Flags().StringVar(&a.FromURL, "from-json-url", "", "https URL of a JSON document whose --json-key array lists the source CIDRs (instead of --from)")
	allow.Flags().StringVar(&a.JSONKey, "json-key", "", "key of the CIDR array in the --from-json-url document, e.g. hooks")
	allow.Flags().StringVar(&a.FromGroup, "from-group", "", "name of the security group whose members are the source (remote-group rule, IPv4 and IPv6), instead of --from")
	allow.Flags().IntSliceVar(&a.Ports, "port", nil, "port (repeatable)")
	allow.Flags().StringVar(&a.Proto, "proto", "", "protocol of the rule: tcp (the default) or udp; required with --world-service")
	allow.Flags().BoolVar(&a.CreateGroup, "create-group", false, "create the group when it does not exist")
	allow.Flags().BoolVar(&a.AllowShared, "allow-shared", false, "allow a group that more than one server carries")
	allow.Flags().BoolVar(&a.WorldACME, "world-acme", false, "open tcp/80 from 0.0.0.0/0 and ::/0 (with --port 80): Let's Encrypt HTTP-01 publishes no validation source addresses, so no narrower rule can work; exclusive with --from, --from-json-url, --allow-shared and --create-group, and the group must be carried by exactly one server")
	allow.Flags().BoolVar(&a.WorldService, "world-service", false, "open each --port (with --proto) from 0.0.0.0/0 and ::/0, for a VPN endpoint that cannot be narrowed to a /32 --proto is required, one per call; ONLY tcp/443, udp/443, udp/51820, tcp/1194, udp/1194, udp/500 and udp/4500 are accepted (VPN endpoints), anything else is refused; exclusive with --from, --from-json-url, --from-group, --allow-shared, --create-group and --world-acme, and the group must be carried by exactly one server")
	secgroupVerbs = append(secgroupVerbs, allow)

	var r allowOpts
	revoke := &cobra.Command{
		Use:   "revoke",
		Short: "delete the TCP ingress rules of one host (/32) and port(s) from a security group",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cloud == "" {
				return errors.New("--cloud is required")
			}
			if err := r.validateRevoke(); err != nil {
				return err
			}
			return revokeRules(cmd.Context(), cloud, r, cmd.OutOrStdout())
		},
	}
	revoke.Flags().StringVar(&r.Group, "group", "", "security group name (must match exactly one)")
	revoke.Flags().StringVar(&r.From, "from", "", "source host as a /32 (required)")
	revoke.Flags().IntSliceVar(&r.Ports, "port", nil, "port (repeatable)")
	revoke.Flags().StringVar(&r.Proto, "proto", "", "protocol of the rules to delete: tcp (the default) or udp; required with --world-service")
	revoke.Flags().BoolVar(&r.WorldACME, "world-acme", false, "close the tcp/80 world rules that allow --world-acme opened (with --port 80)")
	revoke.Flags().BoolVar(&r.WorldService, "world-service", false, "close the world rules for each --port and --proto (required), whatever the port, including one allow refuses; says so when no rule matched")
	secgroupVerbs = append(secgroupVerbs, revoke)

	var group, server string
	attachCmd := &cobra.Command{
		Use:   "attach",
		Short: "add an existing security group to every port of one server, keeping its other groups",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cloud == "" {
				return errors.New("--cloud is required")
			}
			if group == "" || server == "" {
				return errors.New("--group and --server are required")
			}
			return attach(cmd.Context(), cloud, group, server, cmd.OutOrStdout())
		},
	}
	attachCmd.Flags().StringVar(&group, "group", "", "security group name")
	attachCmd.Flags().StringVar(&server, "server", "", "server name (exact)")
	secgroupVerbs = append(secgroupVerbs, attachCmd)

	var rg string
	rulesCmd := &cobra.Command{
		Use:   "rules",
		Short: "list a security group's rules and the servers that carry it (read-only)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cloud == "" {
				return errors.New("--cloud is required")
			}
			if rg == "" {
				return errors.New("--group is required")
			}
			return listRules(cmd.Context(), cloud, rg, cmd.OutOrStdout())
		},
	}
	rulesCmd.Flags().StringVar(&rg, "group", "", "security group name")
	secgroupVerbs = append(secgroupVerbs, rulesCmd)

	var o createOpts
	create := &cobra.Command{
		Use:   "create",
		Short: "boot a VM on a private or shared network with an SSH-only security group (optional data volume)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cloud == "" {
				return errors.New("--cloud is required")
			}
			if err := o.validate(); err != nil {
				return err
			}
			return create(cmd.Context(), cloud, o, cmd.OutOrStdout())
		},
	}
	f := create.Flags()
	f.StringVar(&o.Name, "name", "", "server name")
	f.StringVar(&o.Network, "network", "", "private network name")
	f.StringVar(&o.ImageMatch, "image-match", "debian-13", "case-insensitive substring of the image name")
	f.StringVar(&o.Flavor, "flavor", "", "flavor name (default: smallest that fits)")
	f.StringVar(&o.PubKeyFile, "pubkey-file", "", "public key file to register as a keypair")
	f.StringVar(&o.Keypair, "keypair", "", "existing keypair name (instead of --pubkey-file)")
	f.BoolVar(&o.NoKey, "no-key", false, "boot with no keypair at all (instead of --pubkey-file or --keypair); without --security-group the command still opens tcp/22 from --ssh-from")
	f.StringVar(&o.SSHFrom, "ssh-from", "", "CIDR allowed to reach TCP 22 (required, never 0.0.0.0/0)")
	f.IntVar(&o.MinDisk, "min-disk", 8, "smallest root disk, GB")
	f.IntVar(&o.MinRAM, "min-ram", 1024, "smallest RAM, MB")
	f.StringVar(&o.SGName, "sg-name", "", "name of the dedicated security group to create (default <name>-ssh)")
	f.IntVar(&o.VolumeGB, "volume-gb", 0, "create and attach a data volume of this many GB (0: none)")
	f.BoolVar(&o.DryRun, "dry-run", false, "resolve everything, create nothing")
	f.StringVar(&o.UserDataFile, "user-data-file", "", "send this file as user_data instead of the default cloud-config (security updates); never put a secret in it, but see --user-data-fill")
	f.StringArrayVar(&o.UserDataFill, "user-data-fill", nil, "NAME=FILE: replace @NAME@, found exactly once in --user-data-file, by FILE's base64 characters (a private regular file; repeatable). No other @NAME@ may be left unfilled. The value stays readable in the server's user_data until the server is deleted: single-use, short-lived credentials only")
	f.BoolVar(&o.ConfigDrive, "config-drive", false, "ask Nova for a config drive")
	f.StringArrayVar(&o.ExtraNetworks, "extra-network", nil, "also plug a NIC on this network, after --network (repeatable)")
	f.StringVar(&o.SecurityGroup, "security-group", "", "boot with this existing group, creating and changing none (instead of --ssh-from); refused if it is world-open")
	serverVerbs = append(serverVerbs, create, hostKeysCmd(&cloud), consoleCmd(&cloud), resizeCmd(&cloud), deleteCmd(&cloud),
		rebootCmd(&cloud), shelveCmd(&cloud), unshelveCmd(&cloud), backupCmd(&cloud), restoreCmd(&cloud),
		serverVolumesCmd(&cloud), resourceGroup("screen", "a server's console screen: capture", screenTimelineCmd(&cloud)),
		serverListCmd(&cloud), serverTagCmd(&cloud))
	secgroupVerbs = append([]*cobra.Command{groupCmd(&cloud)}, secgroupVerbs...)

	buildWindows := imageBuildWindowsCmd(&cloud)
	buildWindows.AddCommand(imageBuildWindowsKVMCmd(&cloud))
	build := imageBuildCmd(&cloud)
	build.AddCommand(buildWindows)

	root.AddCommand(
		resourceGroup("server", "Nova servers: list, tag, create, delete, reboot, resize, shelve, unshelve, backup, restore, hostkeys, console, volumes, screen capture", serverVerbs...),
		resourceGroup("secgroup", "Neutron security groups: create, allow, revoke, rules, attach", secgroupVerbs...),
		resourceGroup("image", "Glance images: list, build, upload, download, delete", imageListCmd(&cloud), build, imageCmd(&cloud), imageDownloadCmd(&cloud), imageDeleteCmd(&cloud)),
		floatingGroupCmd(&cloud),
		volumeGroupCmd(&cloud),
		snapshotGroupCmd(&cloud),
		flavorGroupCmd(&cloud),
		quotaCmd(&cloud),
		bucketGroupCmd(&cloud),
		objectGroupCmd(&cloud),
		s3keyGroupCmd(&cloud),
	)
	return root
}

type createOpts struct {
	Name, Network, ImageMatch, Flavor, PubKeyFile, Keypair, SSHFrom string
	SGName                                                          string
	MinDisk, MinRAM, VolumeGB                                       int
	DryRun                                                          bool
	UserDataFile                                                    string
	ConfigDrive                                                     bool
	ExtraNetworks                                                   []string
	SecurityGroup                                                   string
	NoKey                                                           bool
	UserDataFill                                                    []string
}

// maxUserData is what fits Nova's 65535-byte limit once base64-encoded.
const maxUserData = 49149

// userDataFor returns the user_data to send: the file when one is named, else
// the default cloud-config.
func userDataFor(file string) ([]byte, error) {
	if file == "" {
		return []byte(userData), nil
	}
	// A pipe or a device would block or never end: a regular file only.
	st, err := os.Stat(file)
	if err != nil {
		return nil, fmt.Errorf("--user-data-file: %w", err)
	}
	if !st.Mode().IsRegular() || st.Size() == 0 || st.Size() > maxUserData {
		return nil, fmt.Errorf("--user-data-file %s: want a regular file of 1 to %d bytes", file, maxUserData)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("--user-data-file: %w", err)
	}
	return b, nil
}

func (o createOpts) sgName() string {
	if o.SGName != "" {
		return o.SGName
	}
	return o.Name + "-ssh"
}

func (o createOpts) validate() error {
	if o.Name == "" || o.Network == "" {
		return errors.New("--name and --network are required")
	}
	const oneKey = "exactly one of --pubkey-file, --keypair and --no-key is required"
	if !o.NoKey && o.PubKeyFile == "" && o.Keypair == "" {
		return errors.New(oneKey)
	}
	if o.NoKey {
		if o.PubKeyFile != "" || o.Keypair != "" {
			return errors.New(oneKey)
		}
	} else if (o.PubKeyFile == "") == (o.Keypair == "") {
		return errors.New("exactly one of --pubkey-file and --keypair is required")
	}
	if len(o.UserDataFill) > 0 && o.UserDataFile == "" {
		return errors.New("--user-data-fill needs --user-data-file")
	}
	if o.VolumeGB < 0 || o.VolumeGB > 16000 {
		return fmt.Errorf("--volume-gb %d out of range", o.VolumeGB)
	}
	if o.SecurityGroup != "" {
		if o.SSHFrom != "" || o.SGName != "" {
			return errors.New("--security-group creates no group: drop --ssh-from and --sg-name")
		}
		return nil
	}
	return checkCIDR(o.SSHFrom)
}

// checkCIDR refuses an absent, malformed or world-open source.
func checkCIDR(s string) error {
	if s == "" {
		return errors.New("--ssh-from is required")
	}
	p, err := netip.ParsePrefix(s)
	if err != nil {
		return fmt.Errorf("--ssh-from: %w", err)
	}
	if tooWide(p) {
		return errors.New("--ssh-from: refusing a world-open prefix")
	}
	return nil
}

type allowOpts struct {
	Group, From string
	// FromURL and JSONKey read the sources from a JSON document (for GitHub,
	// https://api.github.com/meta and "hooks") instead of one --from host.
	FromURL, JSONKey string
	// FromGroup names a security group as the source (a remote-group rule): the
	// members of that group, and nobody else, reach the ports.
	FromGroup string
	// Proto is "tcp" (also when empty) or "udp".
	Proto string
	Ports []int
	// CreateGroup makes the group when absent; AllowShared lets a rule go into
	// a group that more than one server carries.
	CreateGroup, AllowShared bool
	// WorldACME opens (or, for revoke, closes) tcp/80 from the whole internet
	// and nothing else: Let's Encrypt publishes no HTTP-01 validation source
	// addresses, so no narrower rule can work.
	WorldACME bool
	// WorldService opens (or, for revoke, closes) each listed service port
	// from the whole internet, for a VPN endpoint that cannot be narrowed to a
	// /32. Opening is limited to worldServiceAllowed; closing any port is allowed.
	WorldService bool
}

// Prefix lengths below these are treated as "the world": a /0 obviously, and
// two /1 halves (or any wide slice) hand a source space no host-level rule can
// justify. IPv4 /8 is one organisation's allocation (16.7M addresses), the
// widest a legitimate source reaches; IPv6 /16 is far wider than any RIR
// allocation to one holder (those start at /12 for the registries
// themselves, /19-/32 for ISPs), so a shorter prefix is not a source but a
// slice of the whole address space. A set of narrower prefixes that together
// cover the space cannot be recognised prefix by prefix; the one-server
// invariant is the defence there.
const (
	minV4Bits = 8
	minV6Bits = 16
)

// tooWide reports whether a prefix is wide enough to count as any source. The
// one definition used by --ssh-from, --from-json-url and the world-open test
// of attach; it works on the parsed prefix, never on its spelling (0::/0 and
// ::/0 are the same).
func tooWide(p netip.Prefix) bool {
	a := p.Addr().Unmap()
	if a.Is4() {
		bits := p.Bits()
		if p.Addr().Is4In6() {
			bits -= 96
		}
		return bits < minV4Bits
	}
	return p.Bits() < minV6Bits
}

// worldRule reports whether an ingress rule accepts any source: no remote
// group and either no prefix at all (Neutron reads that as any address) or a
// prefix that tooWide. A prefix osvm cannot parse fails CLOSED: it counts as
// world, because Neutron may read a spelling netip refuses, and a guard that
// passes what it cannot read is not a guard.
func worldRule(r rules.SecGroupRule) bool {
	if r.Direction != "ingress" {
		return false
	}
	if r.RemoteIPPrefix == "" {
		return r.RemoteGroupID == ""
	}
	p, err := netip.ParsePrefix(r.RemoteIPPrefix)
	return err != nil || tooWide(p)
}

// ruleProto reduces a Neutron rule protocol to "tcp", "udp", "any" or the
// lower-cased original. The API accepts a name, an IANA number, "any" and null
// (read as ""): "6" is tcp, "17" is udp, "0", "any" and null are every
// protocol (OpenStack Networking API ref, security-group-rules, protocol).
//
// A number is read by VALUE: Neutron's convert_protocol
// (neutron-lib / neutron extensions/securitygroup.py) checks int(value) but
// stores the string as typed, so "06", "+6", " 6" and "017" all reach us.
// A string that is neither a plain name nor a number osvm can parse (Python's
// int() also takes underscores and non-ASCII digits) returns protoUnknown,
// which revoke treats as matching: a world rule is then reported LEFT rather
// than silently passed over (fail closed, as worldRule does).
func ruleProto(s string) string {
	if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
		switch n {
		case 0:
			return "any"
		case 6:
			return "tcp"
		case 17:
			return "udp"
		}
		return strconv.Itoa(n)
	}
	p := strings.ToLower(s)
	switch p {
	case "", "any":
		return "any"
	}
	// a name starts with a letter and holds letters, digits and hyphens
	// (ipv6-icmp, icmpv6, ipv6-frag...); Neutron lowercases names.
	for i, c := range p {
		letter := c >= 'a' && c <= 'z'
		if !(letter || (i > 0 && (c == '-' || (c >= '0' && c <= '9')))) {
			return protoUnknown
		}
	}
	return p
}

// protoUnknown is what ruleProto returns for a protocol it cannot classify.
const protoUnknown = "?"

// coversPort reports whether a rule's port range includes p. No range at all
// is every port; a minimum without a maximum (decoded as 0) is read as open
// to the top, the safe side.
func coversPort(r rules.SecGroupRule, p int) bool {
	lo, hi := r.PortRangeMin, r.PortRangeMax
	if hi == 0 { // also no range at all (0-0): lo is 0, so every port
		hi = 65535
	}
	return lo <= p && p <= hi
}

// worldSources are the prefixes --world-acme and --world-service open; they
// are the only world prefixes osvm will ever write.
var worldSources = []string{"0.0.0.0/0", "::/0"}

func (a allowOpts) validate() error {
	if a.WorldACME && a.WorldService {
		return errors.New("--world-acme and --world-service are exclusive")
	}
	if a.WorldACME {
		return a.validateWorldACME()
	}
	if a.WorldService {
		return a.validateWorldService(false)
	}
	if a.Group == "" || len(a.Ports) == 0 {
		return errors.New("--group and at least one --port are required")
	}
	for _, p := range a.Ports {
		if p < 1 || p > 65535 {
			return fmt.Errorf("--port %d out of range", p)
		}
	}
	if a.proto() == "" {
		return fmt.Errorf("--proto %q: tcp or udp", a.Proto)
	}
	if a.FromGroup != "" {
		if a.From != "" || a.FromURL != "" || a.JSONKey != "" {
			return errors.New("--from-group is exclusive with --from and --from-json-url")
		}
		return nil
	}
	if a.FromURL != "" {
		if a.From != "" {
			return errors.New("--from and --from-json-url are exclusive")
		}
		if a.JSONKey == "" {
			return errors.New("--from-json-url needs --json-key")
		}
		return nil
	}
	pre, err := netip.ParsePrefix(a.From)
	if err != nil {
		return fmt.Errorf("--from: %w", err)
	}
	if !pre.Addr().Is4() || pre.Bits() != 32 {
		return errors.New("--from: a single IPv4 host (/32) is required")
	}
	return nil
}

// validateWorldACME refuses everything but tcp/80 on an existing group, with
// no other source and no sharing: the flag is one narrow exception, not a
// way to open anything.
func (a allowOpts) validateWorldACME() error {
	if a.Group == "" {
		return errors.New("--group is required")
	}
	switch {
	case a.From != "":
		return errors.New("--world-acme: exclusive with --from")
	case a.FromURL != "" || a.JSONKey != "":
		return errors.New("--world-acme: exclusive with --from-json-url")
	case a.FromGroup != "":
		return errors.New("--world-acme: exclusive with --from-group")
	case a.AllowShared:
		return errors.New("--world-acme: exclusive with --allow-shared")
	case a.CreateGroup:
		return errors.New("--world-acme: exclusive with --create-group")
	case a.Proto != "" && a.Proto != "tcp":
		return errors.New("--world-acme: tcp only")
	case len(a.Ports) != 1 || a.Ports[0] != 80:
		return errors.New("--world-acme: port 80 only (--port 80)")
	}
	return nil
}

// worldServiceAllowed is the ALLOW list of protocol/port pairs --world-service
// may open to the internet: those a VPN endpoint needs and nothing else (a
// deny list always misses a port: memcached, etcd, kubelet, snmp...). One
// list, one test entry per pair. Closing any rule is always allowed.
//   - tcp/443 and udp/443: TLS VPNs (OpenVPN/SSTP/WireGuard-over-TLS) and QUIC
//   - udp/51820: WireGuard's conventional port
//   - tcp/1194 and udp/1194: OpenVPN's registered port (IANA)
//   - udp/500 and udp/4500: IPsec IKE and NAT traversal (RFC 7296, RFC 3948)
var worldServiceAllowed = []struct {
	proto string
	port  int
	why   string
}{
	{"tcp", 443, "tls vpn"},
	{"udp", 443, "quic vpn"},
	{"udp", 51820, "wireguard"},
	{"tcp", 1194, "openvpn"},
	{"udp", 1194, "openvpn"},
	{"udp", 500, "ipsec ike"},
	{"udp", 4500, "ipsec nat-t"},
}

// worldServiceAllows reports whether proto/port may be opened to the world.
func worldServiceAllows(proto string, port int) bool {
	for _, e := range worldServiceAllowed {
		if e.proto == proto && e.port == port {
			return true
		}
	}
	return false
}

// worldServiceAllowedList names the allowed set for a refusal message.
func worldServiceAllowedList() string {
	var s []string
	for _, e := range worldServiceAllowed {
		s = append(s, fmt.Sprintf("%s/%d", e.proto, e.port))
	}
	return strings.Join(s, ", ")
}

// validateRevoke is validate for the revoke verb: closing a world rule is never
// an exposure, so --world-service keeps its exclusivity, range and --proto
// checks but not the allowed-set check.
func (a allowOpts) validateRevoke() error {
	if a.WorldService && !a.WorldACME {
		return a.validateWorldService(true)
	}
	return a.validate()
}

// A check-then-act window remains (accepted, documented): allow counts the
// group's servers, and attach reads the other carriers, some requests before
// they write, so two concurrent attaches, or an attach racing an allow, can
// both pass. Neutron and Nova offer no compare-and-set on a security group;
// run these verbs one at a time per group.
//
// validateWorldService refuses everything but explicitly listed service ports
// (only worldServiceAllowed when opening) on an existing group, with no other source and no sharing. --proto is required.
func (a allowOpts) validateWorldService(closing bool) error {
	if a.Group == "" {
		return errors.New("--group is required")
	}
	switch {
	case a.From != "":
		return errors.New("--world-service: exclusive with --from")
	case a.FromURL != "" || a.JSONKey != "":
		return errors.New("--world-service: exclusive with --from-json-url")
	case a.FromGroup != "":
		return errors.New("--world-service: exclusive with --from-group")
	case a.AllowShared:
		return errors.New("--world-service: exclusive with --allow-shared")
	case a.CreateGroup:
		return errors.New("--world-service: exclusive with --create-group")
	case len(a.Ports) == 0:
		return errors.New("--world-service: --port is required")
	}
	for _, p := range a.Ports {
		switch {
		case p < 1 || p > 65535:
			return fmt.Errorf("--world-service: --port %d out of range", p)
		}
	}
	if a.Proto == "" {
		return errors.New("--world-service: --proto is required (tcp or udp)")
	}
	if a.proto() == "" {
		return fmt.Errorf("--world-service: --proto %q: tcp or udp", a.Proto)
	}
	if !closing {
		for _, p := range a.Ports {
			if !worldServiceAllows(string(a.proto()), p) {
				return fmt.Errorf("--world-service: %s/%d is not opened to the world; the allowed set is %s", a.proto(), p, worldServiceAllowedList())
			}
		}
	}
	return nil
}

// proto is the rule protocol, "" when it is neither tcp nor udp.
func (a allowOpts) proto() rules.RuleProtocol {
	switch a.Proto {
	case "", "tcp":
		return rules.ProtocolTCP
	case "udp":
		return rules.ProtocolUDP
	}
	return ""
}

// allowRules adds one ingress rule (TCP, or UDP with --proto udp) per port from a single host, skipping a
// rule the group already has, so a repeat changes nothing.
func allowRules(ctx context.Context, cloud string, a allowOpts, w io.Writer) error {
	sources := []string{a.From}
	if a.WorldACME || a.WorldService {
		sources = worldSources
	}
	if a.FromURL != "" {
		var err error
		if sources, err = fetchCIDRs(ctx, a.FromURL, a.JSONKey); err != nil {
			return err
		}
	}
	c, err := connect(ctx, cloud)
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "project:", projectName(c.provider))
	gs, err := collect(ctx, groups.List(c.network, groups.ListOpts{Name: a.Group}), groups.ExtractGroups)
	if err != nil {
		return fmt.Errorf("security group %q: %w", a.Group, err)
	}
	if len(gs) == 0 && a.CreateGroup {
		g, err := groups.Create(ctx, c.network, groups.CreateOpts{Name: a.Group, Description: "created by osvm secgroup allow --create-group"}).Extract()
		if err != nil {
			return fmt.Errorf("create security group %q: %w", a.Group, err)
		}
		fmt.Fprintf(w, "group created: %s id=%s\n", g.Name, g.ID)
		gs = []groups.SecGroup{*g}
	}
	if len(gs) != 1 {
		return fmt.Errorf("security group %q: want exactly one, got %d", a.Group, len(gs))
	}
	users, err := attachedServers(ctx, c, a.Group)
	if err != nil {
		return err
	}
	if a.WorldService && len(users) != 1 {
		return fmt.Errorf("--world-service: security group %q must be carried by exactly one server, it is carried by %d", a.Group, len(users))
	}
	if a.WorldACME && len(users) != 1 {
		return fmt.Errorf("--world-acme: security group %q must be carried by exactly one server, it is carried by %d", a.Group, len(users))
	}
	if len(users) > 1 && !a.AllowShared {
		return fmt.Errorf("security group %q is attached to %d servers (%s): a rule here opens all of them; pass --allow-shared to do it anyway, or use a group of its own", a.Group, len(users), strings.Join(users, ", "))
	}
	if a.FromGroup != "" {
		return allowFromGroup(ctx, c, gs[0], a, w)
	}
	for _, src := range sources {
		have := map[int]string{}
		for _, r := range gs[0].Rules {
			if isHostRule(r, src, a.proto()) && r.PortRangeMin == r.PortRangeMax {
				have[r.PortRangeMin] = r.ID
			}
		}
		et := rules.EtherType4
		if pre, _ := netip.ParsePrefix(src); pre.Addr().Is6() {
			et = rules.EtherType6
		}
		for _, p := range a.Ports {
			if id := have[p]; id != "" {
				fmt.Fprintf(w, "rule exists: %s/%d from %s in %s id=%s\n", a.proto(), p, src, cleanText(gs[0].Name), cleanText(id))
				continue
			}
			r, err := rules.Create(ctx, c.network, rules.CreateOpts{
				SecGroupID: gs[0].ID, Direction: rules.DirIngress, EtherType: et,
				Protocol: a.proto(), PortRangeMin: p, PortRangeMax: p, RemoteIPPrefix: src,
			}).Extract()
			if err != nil {
				return fmt.Errorf("rule %s/%d from %s: %w", a.proto(), p, src, err)
			}
			fmt.Fprintf(w, "rule added: %s/%d from %s in %s id=%s\n", a.proto(), p, src, cleanText(gs[0].Name), cleanText(r.ID))
		}
	}
	return nil
}

// httpClient fetches --from-json-url; tests replace it.
var httpClient = &http.Client{Timeout: 15 * time.Second}

// maxSources bounds how many CIDRs one source may open in a group.
const maxSources = 200

// fetchCIDRs reads the array under key of the JSON object at url and returns
// its CIDRs, refusing anything that is not an https URL, a well-formed prefix
// or that would open the world. It is read at run time so the list is never
// copied into a script.
func fetchCIDRs(ctx context.Context, url, key string) ([]string, error) {
	if !strings.HasPrefix(url, "https://") {
		return nil, errors.New("--from-json-url: https only")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("--from-json-url: %w", err)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("--from-json-url: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("--from-json-url: %s answered %d", url, resp.StatusCode)
	}
	var doc map[string]json.RawMessage
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("--from-json-url: %w", err)
	}
	var list []string
	if raw, ok := doc[key]; !ok {
		return nil, fmt.Errorf("--from-json-url: no key %q in the reply", key)
	} else if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("--from-json-url: key %q is not a list of strings: %w", key, err)
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("--from-json-url: key %q is empty", key)
	}
	if len(list) > maxSources {
		return nil, fmt.Errorf("--from-json-url: %d prefixes, more than %d", len(list), maxSources)
	}
	var out []string
	seen := map[string]bool{}
	for _, s := range list {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, fmt.Errorf("--from-json-url: %w", err)
		}
		if tooWide(p) {
			return nil, fmt.Errorf("--from-json-url: refusing a world-open prefix %s", s)
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out, nil
}

func isHostRule(r rules.SecGroupRule, from string, proto rules.RuleProtocol) bool {
	return r.Direction == "ingress" && r.Protocol == string(proto) && r.RemoteIPPrefix == from
}

// attachedServers names the servers that carry the group.
func attachedServers(ctx context.Context, c *clients, group string) ([]string, error) {
	ss, err := collect(ctx, servers.List(c.compute, servers.ListOpts{}), servers.ExtractServers)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, s := range ss {
		for _, g := range s.SecurityGroups {
			if g["name"] == group {
				names = append(names, s.Name)
			}
		}
	}
	return names, nil
}

// oneGroup finds exactly one security group by name.
func oneGroup(ctx context.Context, c *clients, name string) (groups.SecGroup, error) {
	gs, err := collect(ctx, groups.List(c.network, groups.ListOpts{Name: name}), groups.ExtractGroups)
	if err != nil {
		return groups.SecGroup{}, fmt.Errorf("security group %q: %w", name, err)
	}
	if len(gs) != 1 {
		return groups.SecGroup{}, fmt.Errorf("security group %q: want exactly one, got %d", name, len(gs))
	}
	return gs[0], nil
}

// worldOpen reports whether the group has an ingress rule from any source, by
// any spelling (see worldRule); egress rules to 0.0.0.0/0 are the default and
// do not count.
func worldOpen(g groups.SecGroup) bool {
	return slices.ContainsFunc(g.Rules, worldRule)
}

// attach adds the group to every port of the named server, keeping the ports'
// other groups.
func attach(ctx context.Context, cloud, group, server string, w io.Writer) error {
	c, err := connect(ctx, cloud)
	if err != nil {
		return err
	}
	g, err := oneGroup(ctx, c, group)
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
	if worldOpen(g) {
		for _, other := range ss {
			if other.ID == hit[0].ID {
				continue
			}
			for _, sg := range other.SecurityGroups {
				if sg["name"] == group {
					return fmt.Errorf("security group %q has a world-open ingress rule (a source of any address: no prefix and no remote group, an IPv4 prefix shorter than /%d or an IPv6 one shorter than /%d) and server %q already carries it: refusing to attach it to %q too", group, minV4Bits, minV6Bits, other.Name, server)
				}
			}
		}
	}
	ps, err := collect(ctx, ports.List(c.network, ports.ListOpts{DeviceID: hit[0].ID}), ports.ExtractPorts)
	if err != nil {
		return err
	}
	if len(ps) == 0 {
		return fmt.Errorf("server %q has no port", server)
	}
	for _, p := range ps {
		ids := append([]string{}, p.SecurityGroups...)
		if !slices.Contains(ids, g.ID) {
			ids = append(ids, g.ID)
			if _, err := ports.Update(ctx, c.network, p.ID, ports.UpdateOpts{SecurityGroups: &ids}).Extract(); err != nil {
				return fmt.Errorf("port %s: %w", p.ID, err)
			}
		}
		fmt.Fprintf(w, "attached: %s to %s port=%s groups=%d\n", cleanText(g.Name), server, p.ID, len(ids))
	}
	return nil
}

// revokeRules deletes the single-port ingress rules (--proto, default tcp) of
// one source and port from a group; the world forms also report a world rule
// that covers the port through a range and fail rather than say "no rule".
func revokeRules(ctx context.Context, cloud string, a allowOpts, w io.Writer) error {
	c, err := connect(ctx, cloud)
	if err != nil {
		return err
	}
	g, err := oneGroup(ctx, c, a.Group)
	if err != nil {
		return err
	}
	sources := []string{a.From}
	if a.WorldACME || a.WorldService {
		sources = worldSources
	}
	deleted := map[string]bool{}
	for _, src := range sources {
		for _, p := range a.Ports {
			n := 0
			for _, r := range g.Rules {
				if isHostRule(r, src, a.proto()) && r.PortRangeMin == p && r.PortRangeMax == p {
					if err := rules.Delete(ctx, c.network, r.ID).ExtractErr(); err != nil {
						return fmt.Errorf("delete rule %s: %w", r.ID, err)
					}
					n++
					deleted[r.ID] = true
					fmt.Fprintf(w, "rule deleted: %s/%d from %s in %s id=%s\n", a.proto(), p, src, cleanText(g.Name), cleanText(r.ID))
				}
			}
			if n == 0 {
				// Exit 0: a repeated revoke is idempotent, but never silent.
				fmt.Fprintf(w, "no rule matched: %s/%d from %s in %s\n", a.proto(), p, src, cleanText(g.Name))
			}
		}
	}
	if !(a.WorldACME || a.WorldService) {
		return nil
	}
	// A world rule over a RANGE (or all ports, or any protocol) still opens a
	// requested port. osvm only ever writes single-port rules, so it does not
	// delete or split a rule it did not write: it names the rule, leaves it
	// and fails, because the port stays open to the internet.
	left := 0
	for _, p := range a.Ports {
		for _, r := range g.Rules {
			if rp := ruleProto(r.Protocol); !deleted[r.ID] && worldRule(r) && (rp == "any" || rp == protoUnknown || rp == string(a.proto())) && coversPort(r, p) {
				left++
				fmt.Fprintf(w, "world rule LEFT: %s/%d is still open to the world through id=%s (proto %q ports %d-%d from %q) in %s; osvm does not edit a rule it did not write, delete it by hand\n",
					a.proto(), p, cleanText(r.ID), cleanText(r.Protocol), r.PortRangeMin, r.PortRangeMax, cleanText(r.RemoteIPPrefix), cleanText(g.Name))
			}
		}
	}
	if left > 0 {
		return fmt.Errorf("%d world rule(s) still cover the requested ports in %q", left, g.Name)
	}
	return nil
}

// listRules prints a group's rules and the servers that carry it (read-only).
func listRules(ctx context.Context, cloud, group string, w io.Writer) error {
	c, err := connect(ctx, cloud)
	if err != nil {
		return err
	}
	g, err := oneGroup(ctx, c, group)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "group %s id=%s rules=%d\n", cleanText(g.Name), cleanText(g.ID), len(g.Rules))
	for _, r := range g.Rules {
		fmt.Fprintf(w, "rule id=%s %s %s %d-%d from=%s ethertype=%s\n", cleanText(r.ID), cleanText(r.Direction), cleanText(r.Protocol), r.PortRangeMin, r.PortRangeMax, cleanText(r.RemoteIPPrefix), cleanText(r.EtherType))
	}
	users, err := attachedServers(ctx, c, group)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "attached to: %s\n", strings.Join(users, ", "))
	return nil
}

// pickFlavor returns the smallest flavor (RAM, then vCPUs, then disk) that has
// at least minRAM MB and minDisk GB, or the named one.
func pickFlavor(all []flavors.Flavor, name string, minRAM, minDisk int) (flavors.Flavor, error) {
	if name != "" {
		for _, f := range all {
			if f.Name == name {
				return f, nil
			}
		}
		return flavors.Flavor{}, fmt.Errorf("flavor %q not found", name)
	}
	var fit []flavors.Flavor
	for _, f := range all {
		if f.RAM >= minRAM && f.Disk >= minDisk {
			fit = append(fit, f)
		}
	}
	if len(fit) == 0 {
		return flavors.Flavor{}, errors.New("no flavor fits")
	}
	sort.Slice(fit, func(i, j int) bool {
		a, b := fit[i], fit[j]
		if a.RAM != b.RAM {
			return a.RAM < b.RAM
		}
		if a.VCPUs != b.VCPUs {
			return a.VCPUs < b.VCPUs
		}
		return a.Disk < b.Disk
	})
	return fit[0], nil
}

// pickImage returns the newest active image whose name contains match.
func pickImage(all []images.Image, match string) (images.Image, error) {
	var hit []images.Image
	for _, im := range all {
		if im.Status == "active" && strings.Contains(strings.ToLower(im.Name), strings.ToLower(match)) {
			hit = append(hit, im)
		}
	}
	if len(hit) == 0 {
		return images.Image{}, fmt.Errorf("no active image matches %q", match)
	}
	sort.Slice(hit, func(i, j int) bool { return hit[i].CreatedAt.After(hit[j].CreatedAt) })
	return hit[0], nil
}

// userData is the first-boot cloud-config: security updates only.
const userData = `#cloud-config
package_update: true
package_upgrade: true
package_reboot_if_required: true
`

type clients struct {
	provider *gophercloud.ProviderClient
	compute  *gophercloud.ServiceClient
	network  *gophercloud.ServiceClient
	image    *gophercloud.ServiceClient
	// volume is nil-safe to leave unresolved: only create --volume-gb needs it.
	volume *gophercloud.ServiceClient
}

func connect(ctx context.Context, cloud string) (*clients, error) {
	return connectWith(ctx, cloud, nil)
}

// connectWith is connect with an HTTP client given BEFORE the sign-in, so that
// the keystone request and its answer are bounded too (nil: the default client).
func connectWith(ctx context.Context, cloud string, hc *http.Client) (*clients, error) {
	// A Windows build outlives the keystone token (about an hour), so the
	// client must re-authenticate on a 401 instead of failing the whole build.
	ao, err := clientconfig.AuthOptions(&clientconfig.ClientOpts{Cloud: cloud})
	if err != nil {
		return nil, fmt.Errorf("authenticate %q: %w", cloud, err)
	}
	ao.AllowReauth = true
	var pc *gophercloud.ProviderClient
	// what AuthenticatedClient does, with the client and its redirect policy in
	// place before the sign-in sends the password
	if pc, err = openstack.NewClient(ao.IdentityEndpoint); err == nil {
		if hc != nil {
			pc.HTTPClient = *hc
		}
		pc.HTTPClient.CheckRedirect = keepOrigin(pc.HTTPClient.CheckRedirect)
		g := guardOrigins(pc)
		if err = openstack.Authenticate(ctx, pc, *ao); err == nil {
			g.learn(pc.GetAuthResult())
		}
	}
	if err != nil {
		return nil, fmt.Errorf("authenticate %q: %w", cloud, err)
	}
	c := &clients{provider: pc}
	eo := gophercloud.EndpointOpts{}
	if c.compute, err = openstack.NewComputeV2(pc, eo); err != nil {
		return nil, err
	}
	if c.network, err = openstack.NewNetworkV2(pc, eo); err != nil {
		return nil, err
	}
	if c.image, err = openstack.NewImageV2(pc, eo); err != nil {
		return nil, err
	}
	// Block storage is optional: a catalog without it only refuses --volume-gb.
	if v, err := openstack.NewBlockStorageV3(pc, eo); err == nil {
		c.volume = v
	}
	return c, nil
}

func projectID(pc *gophercloud.ProviderClient) string {
	if r, ok := pc.GetAuthResult().(tokens.CreateResult); ok {
		if p, err := r.ExtractProject(); err == nil && p != nil {
			return p.ID
		}
	}
	return ""
}

func projectName(pc *gophercloud.ProviderClient) string {
	if r, ok := pc.GetAuthResult().(tokens.CreateResult); ok {
		if p, err := r.ExtractProject(); err == nil && p != nil {
			return p.Name + " (" + p.ID + ")"
		}
	}
	return "unknown"
}

// collect reads every page of a listing and decodes it.
func collect[T any](ctx context.Context, p pagination.Pager, extract func(pagination.Page) ([]T, error)) ([]T, error) {
	pg, err := p.AllPages(ctx)
	if err != nil {
		return nil, err
	}
	return extract(pg)
}

func inventory(ctx context.Context, cloud string, w io.Writer) error {
	c, err := connect(ctx, cloud)
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "project:", projectName(c.provider))

	ss, err := collect(ctx, servers.List(c.compute, servers.ListOpts{}), servers.ExtractServers)
	if err != nil {
		return err
	}
	for _, s := range ss {
		var addrs []string
		for net, v := range s.Addresses {
			list, _ := v.([]any)
			for _, e := range list {
				if m, ok := e.(map[string]any); ok {
					addrs = append(addrs, fmt.Sprintf("%s:%v(%v)", net, m["addr"], m["OS-EXT-IPS:type"]))
				}
			}
		}
		sort.Strings(addrs)
		var sgs []string
		for _, g := range s.SecurityGroups {
			sgs = append(sgs, fmt.Sprint(g["name"]))
		}
		fmt.Fprintf(w, "server %s id=%s status=%s keypair=%s secgroups=%s addrs=%s\n", s.Name, s.ID, s.Status, s.KeyName, strings.Join(sgs, ","), strings.Join(addrs, ","))
	}

	ns, err := collect(ctx, networks.List(c.network, networks.ListOpts{}), networks.ExtractNetworks)
	if err != nil {
		return err
	}
	for _, n := range ns {
		fmt.Fprintf(w, "network %s id=%s external=%v shared=%v subnets=%d\n", n.Name, n.ID, false, n.Shared, len(n.Subnets))
	}
	sbs, err := collect(ctx, subnets.List(c.network, subnets.ListOpts{}), subnets.ExtractSubnets)
	if err != nil {
		return err
	}
	for _, s := range sbs {
		fmt.Fprintf(w, "subnet %s cidr=%s net=%s dhcp=%v\n", s.Name, s.CIDR, s.NetworkID, s.EnableDHCP)
	}
	fs, err := collect(ctx, floatingips.List(c.network, floatingips.ListOpts{}), floatingips.ExtractFloatingIPs)
	if err != nil {
		return err
	}
	for _, f := range fs {
		fmt.Fprintf(w, "floatingip %s fixed=%s status=%s\n", f.FloatingIP, f.FixedIP, f.Status)
	}
	ks, err := collect(ctx, keypairs.List(c.compute, nil), keypairs.ExtractKeyPairs)
	if err != nil {
		return err
	}
	for _, k := range ks {
		fmt.Fprintf(w, "keypair %s fingerprint=%s\n", k.Name, k.Fingerprint)
	}
	gs, err := collect(ctx, groups.List(c.network, groups.ListOpts{}), groups.ExtractGroups)
	if err != nil {
		return err
	}
	for _, g := range gs {
		fmt.Fprintf(w, "secgroup %s id=%s rules=%d\n", g.Name, g.ID, len(g.Rules))
	}
	fl, err := collect(ctx, flavors.ListDetail(c.compute, nil), flavors.ExtractFlavors)
	if err != nil {
		return err
	}
	for _, f := range fl {
		fmt.Fprintf(w, "flavor %s vcpus=%d ram=%d disk=%d\n", f.Name, f.VCPUs, f.RAM, f.Disk)
	}
	is, err := collect(ctx, images.List(c.image, images.ListOpts{}), images.ExtractImages)
	if err != nil {
		return err
	}
	for _, im := range is {
		fmt.Fprintf(w, "image %s id=%s status=%s created=%s\n", im.Name, im.ID, im.Status, im.CreatedAt.Format(time.DateOnly))
	}
	return nil
}

// attachVolume creates a blank volume, waits until it is available and
// attaches it to the server (it shows as a new block device in the guest).
func attachVolume(ctx context.Context, c *clients, serverID, name string, gb int, w io.Writer) error {
	v, err := volumes.Create(ctx, c.volume, volumes.CreateOpts{Name: name, Size: gb}, nil).Extract()
	if err != nil {
		return fmt.Errorf("volume: %w", err)
	}
	fmt.Fprintf(w, "volume created: %s id=%s size=%dGB\n", name, v.ID, gb)
	vctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if err := volumes.WaitForStatus(vctx, c.volume, v.ID, "available"); err != nil {
		return fmt.Errorf("volume: %w", err)
	}
	if _, err := volumeattach.Create(ctx, c.compute, serverID, volumeattach.CreateOpts{VolumeID: v.ID}).Extract(); err != nil {
		return fmt.Errorf("attach volume: %w", err)
	}
	fmt.Fprintf(w, "volume attached: %s to %s\n", v.ID, serverID)
	return nil
}

func create(ctx context.Context, cloud string, o createOpts, w io.Writer) error {
	// Read before any cloud call: a bad file must leave nothing behind.
	template, err := userDataFor(o.UserDataFile)
	if err != nil {
		return err
	}
	data, err := fillUserData(template, o.UserDataFill)
	if err != nil {
		return err
	}
	c, err := connect(ctx, cloud)
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "project:", projectName(c.provider))
	if o.VolumeGB > 0 && c.volume == nil {
		return errors.New("--volume-gb: the catalog has no block storage service")
	}

	ns, err := collect(ctx, networks.List(c.network, networks.ListOpts{Name: o.Network}), networks.ExtractNetworks)
	if err != nil || len(ns) != 1 {
		return fmt.Errorf("network %q: want exactly one, got %d (%v)", o.Network, len(ns), err)
	}
	fl, err := collect(ctx, flavors.ListDetail(c.compute, nil), flavors.ExtractFlavors)
	if err != nil {
		return err
	}
	flavor, err := pickFlavor(fl, o.Flavor, o.MinRAM, o.MinDisk)
	if err != nil {
		return err
	}
	is, err := collect(ctx, images.List(c.image, images.ListOpts{}), images.ExtractImages)
	if err != nil {
		return err
	}
	image, err := pickImage(is, o.ImageMatch)
	if err != nil {
		return err
	}
	nics := []servers.Network{{UUID: ns[0].ID}}
	for _, name := range o.ExtraNetworks {
		more, err := collect(ctx, networks.List(c.network, networks.ListOpts{Name: name}), networks.ExtractNetworks)
		if err != nil || len(more) != 1 {
			return fmt.Errorf("network %q: want exactly one, got %d (%v)", name, len(more), err)
		}
		nics = append(nics, servers.Network{UUID: more[0].ID})
	}
	if o.SecurityGroup != "" {
		g, err := oneGroup(ctx, c, o.SecurityGroup)
		if err != nil {
			return err
		}
		if worldOpen(g) {
			return fmt.Errorf("--security-group %s: refusing a group with a world-open ingress rule", g.Name)
		}
		fmt.Fprintf(w, "plan: security-group=%s id=%s (existing, unchanged)\n", g.Name, g.ID)
	}
	// With --security-group there is no source address: the group has its own.
	sshFrom := ""
	if o.SSHFrom != "" {
		sshFrom = " ssh-from=" + o.SSHFrom
	}
	fmt.Fprintf(w, "plan: flavor=%s image=%s network=%s%s\n", flavor.Name, image.Name, ns[0].Name, sshFrom)
	if len(o.ExtraNetworks) > 0 {
		fmt.Fprintf(w, "plan: extra-networks=%s\n", strings.Join(o.ExtraNetworks, ","))
	}
	if o.UserDataFile != "" {
		// Of the template: a filled value's length and hash are not printed.
		fmt.Fprintf(w, "plan: user-data=%s bytes=%d sha256=%x\n", o.UserDataFile, len(template), sha256.Sum256(template))
	}
	for _, spec := range o.UserDataFill {
		name, _, _ := strings.Cut(spec, "=")
		fmt.Fprintf(w, "plan: user-data-fill=%s\n", name)
	}
	if o.NoKey {
		fmt.Fprintln(w, "plan: keypair=none")
	}
	if o.ConfigDrive {
		fmt.Fprintln(w, "plan: config-drive=true")
	}
	if o.DryRun {
		return nil
	}

	key := o.Keypair
	if o.PubKeyFile != "" {
		pub, err := os.ReadFile(o.PubKeyFile)
		if err != nil {
			return err
		}
		key = o.Name + "-key"
		if _, err := keypairs.Create(ctx, c.compute, keypairs.CreateOpts{Name: key, PublicKey: strings.TrimSpace(string(pub))}).Extract(); err != nil {
			return fmt.Errorf("keypair: %w", err)
		}
		fmt.Fprintln(w, "keypair created:", key)
	}

	group := o.SecurityGroup
	var meta map[string]string // names the group this run makes, for delete --with-group
	if group == "" {
		g, err := groups.Create(ctx, c.network, groups.CreateOpts{Name: o.sgName(), Description: "SSH only, from " + o.SSHFrom}).Extract()
		if err != nil {
			return fmt.Errorf("secgroup: %w", err)
		}
		// A new group carries default egress rules; only ingress 22 is added.
		if _, err := rules.Create(ctx, c.network, rules.CreateOpts{
			SecGroupID: g.ID, Direction: rules.DirIngress, EtherType: rules.EtherType4,
			Protocol: rules.ProtocolTCP, PortRangeMin: 22, PortRangeMax: 22, RemoteIPPrefix: o.SSHFrom,
		}).Extract(); err != nil {
			return fmt.Errorf("secgroup rule: %w", err)
		}
		fmt.Fprintln(w, "secgroup created:", g.Name, g.ID)
		group = g.Name
		meta = map[string]string{sgMetaKey: g.ID}
	}

	copts := servers.CreateOpts{
		Name: o.Name, FlavorRef: flavor.ID, ImageRef: image.ID,
		Networks:       nics,
		SecurityGroups: []string{group},
		Metadata:       meta,
		// Encoded here: gophercloud sends bytes that already read as base64
		// unchanged, and the guest must get the file itself.
		UserData: []byte(base64.StdEncoding.EncodeToString(data)),
	}
	if o.ConfigDrive {
		copts.ConfigDrive = &o.ConfigDrive
	}
	srv, err := servers.Create(ctx, c.compute, keypairs.CreateOptsExt{CreateOptsBuilder: copts, KeyName: key}, nil).Extract()
	if err != nil {
		if len(o.UserDataFill) > 0 {
			return withheld(err)
		}
		return fmt.Errorf("server: %w", err)
	}
	fmt.Fprintln(w, "server created:", srv.ID)
	dctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if err := servers.WaitForStatus(dctx, c.compute, srv.ID, "ACTIVE"); err != nil {
		return err
	}
	if o.VolumeGB > 0 {
		if err := attachVolume(ctx, c, srv.ID, o.Name+"-data", o.VolumeGB, w); err != nil {
			return err
		}
	}
	got, err := servers.Get(ctx, c.compute, srv.ID).Extract()
	if err != nil {
		return err
	}
	for net, v := range got.Addresses {
		list, _ := v.([]any)
		for _, e := range list {
			if m, ok := e.(map[string]any); ok {
				fmt.Fprintf(w, "address %s %v\n", net, m["addr"])
			}
		}
	}
	fmt.Fprintf(w, "server %s id=%s status=%s\n", got.Name, got.ID, got.Status)
	return nil
}
