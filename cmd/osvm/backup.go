package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/flavors"
	cquotas "github.com/gophercloud/gophercloud/v2/openstack/compute/v2/quotasets"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/volumeattach"
	"github.com/gophercloud/gophercloud/v2/openstack/image/v2/images"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/networks"
	"github.com/spf13/cobra"
)

// The manifest is what restore needs to rebuild a server whose host was given
// back: everything the server was, except its disks' content, which lives in the
// image and in the volumes that backup keeps.
const (
	manifestVersion = 1
	manifestMax     = 1 << 20
	// volAttachMicroversion is the compute microversion that adds
	// delete_on_termination to the volume attachments (Nova API reference, list
	// volume attachments for an instance).
	volAttachMicroversion = "2.79"
)

type manifest struct {
	Version        int               `json:"version"`
	Created        string            `json:"created"`
	Project        string            `json:"project"`
	Server         manifestServer    `json:"server"`
	Zone           string            `json:"availability_zone"`
	FlavorID       string            `json:"flavor_id"`
	Keypair        string            `json:"keypair"`
	SecurityGroups []string          `json:"security_groups"`
	Networks       []manifestNet     `json:"networks"`
	Metadata       map[string]string `json:"metadata"`
	Volumes        []manifestVolume  `json:"volumes"`
	ImageID        string            `json:"image_id"`
	ImageName      string            `json:"image_name"`
	ImageSize      int64             `json:"image_size"`
	ImageChecksum  string            `json:"image_checksum"`
}

type manifestServer struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type manifestNet struct {
	Name    string `json:"name"`
	ID      string `json:"id"`
	FixedIP string `json:"fixed_ip"`
}

type manifestVolume struct {
	ID     string `json:"id"`
	Device string `json:"device"`
}

// encode is the one serialisation of a manifest: what is written, read back
// and compared.
func (m *manifest) encode() ([]byte, error) {
	b, err := marshalManifest(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// The file operations of the manifest write, one variable each so a test can
// make every step fail on its own.
var (
	marshalManifest = json.MarshalIndent
	createTemp      = os.CreateTemp
	chmodFile       = func(f *os.File, mode os.FileMode) error { return f.Chmod(mode) }
	writeFile       = func(f *os.File, b []byte) error { _, err := f.Write(b); return err }
	syncFile        = func(f *os.File) error { return f.Sync() }
	closeFile       = func(f *os.File) error { return f.Close() }
	linkFile        = os.Link
	removeFile      = os.Remove
	openDir         = os.Open
	readFile        = os.ReadFile
	statFile        = os.Stat
)

// check refuses a manifest that restore should not act on: every id goes into
// a URL path or a request body, so only the id alphabet is accepted.
func (m *manifest) check() error {
	if m.Version != manifestVersion {
		return fmt.Errorf("manifest version %d: this osvm reads version %d", m.Version, manifestVersion)
	}
	if m.ImageSize <= 0 {
		return fmt.Errorf("manifest: image size %d: an empty image cannot hold a root disk", m.ImageSize)
	}
	if m.ImageChecksum == "" {
		return errors.New("manifest: no image checksum: the image's content could not be verified")
	}
	if m.Project == "" {
		return errors.New("manifest: no project: restore could not tell whose server this was")
	}
	ids := []string{m.Server.ID, m.ImageID, m.FlavorID, m.ImageChecksum}
	for _, n := range m.Networks {
		ids = append(ids, n.ID)
		if n.FixedIP != "" {
			if a, err := netip.ParseAddr(n.FixedIP); err != nil || !a.Is4() {
				return fmt.Errorf("manifest: fixed ip %q is not an IPv4 address", n.FixedIP)
			}
		}
	}
	for _, v := range m.Volumes {
		ids = append(ids, v.ID)
		if v.Device != "" && !deviceRE.MatchString(v.Device) {
			return fmt.Errorf("manifest: device %q of volume %s is not a device path", v.Device, v.ID)
		}
	}
	for _, id := range ids {
		if !serverIDPattern.MatchString(id) {
			return fmt.Errorf("manifest: %q is not an id (letters, digits, '-' and '_' only)", id)
		}
	}
	if m.Server.Name == "" || len(m.Networks) == 0 {
		return errors.New("manifest: a server name and at least one network are required")
	}
	return nil
}

func readManifest(path string) (*manifest, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, manifestMax+1))
	if err != nil {
		return nil, err
	}
	return decodeManifest(b, path)
}

// decodeManifest is the one reading of a manifest's bytes, shared by restore
// and by the read-back of backup: size cap, strict decoding, check.
func decodeManifest(b []byte, path string) (*manifest, error) {
	if len(b) > manifestMax {
		return nil, fmt.Errorf("manifest %s is larger than %d bytes: refusing", path, manifestMax)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var m manifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("manifest %s: %w", path, err)
	}
	if err := m.check(); err != nil {
		return nil, err
	}
	return &m, nil
}

// volatileBase is the fixed part of the list, and the one the --help prints.
var volatileBase = []string{"/tmp", "/private/tmp", "/var/folders", "/private/var/folders", "/dev/shm", "/run", "/var/run", "/private/var/run"}

// volatileRoots are the directories a manifest must never live in: a reboot or
// a cleaner removes them, and the manifest is the only record of the server. A
// variable so a test can point the guard away from its own temporary directory.
var volatileRoots = func() []string {
	r := slices.Clone(volatileBase)
	if t := os.Getenv("TMPDIR"); t != "" {
		r = append(r, filepath.Clean(t))
		if e, err := filepath.EvalSymlinks(t); err == nil {
			r = append(r, e)
		}
	}
	return r
}

// under compares without regard to case: the default macOS volume is case
// insensitive, so /TMP/x is /tmp/x there. On a case-sensitive system this
// refuses a few more directories, which is the safe side.
func under(path, root string) bool {
	rel, err := filepath.Rel(strings.ToLower(root), strings.ToLower(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// manifestTarget resolves the manifest path (symlinks of its directory
// followed, so /tmp cannot hide behind a link) and refuses a volatile
// directory, a missing directory and a file that already exists: an earlier
// manifest is never overwritten.
func manifestTarget(p string) (string, error) {
	if p == "" {
		return "", errors.New("--manifest is required")
	}
	abs, err := absPath(p)
	if err != nil {
		return "", err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", fmt.Errorf("manifest directory: %w", err)
	}
	full := filepath.Join(dir, filepath.Base(abs))
	for _, r := range volatileRoots() {
		if under(full, r) {
			return "", fmt.Errorf("--manifest %s is under %s, a directory that does not survive: use a durable directory", full, r)
		}
	}
	if _, err := os.Lstat(full); err == nil {
		return "", fmt.Errorf("manifest %s already exists: refusing to overwrite it", full)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return full, nil
}

// absPath is filepath.Abs, a variable so a test can lose the working directory.
var absPath = filepath.Abs

// writeManifestFile writes data durably: a temporary file in the same
// directory (mode 0600), fsync, a hard link to the final name (link(2) fails
// with EEXIST when the name exists, where rename would replace it silently),
// removal of the temporary name, fsync of the directory. A variable so a test
// can make the disk lie.
var writeManifestFile = func(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := createTemp(dir, ".manifest-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if err := chmodFile(tmp, 0o600); err != nil {
		tmp.Close()
		removeFile(name)
		return err
	}
	if err := writeFile(tmp, data); err != nil {
		tmp.Close()
		removeFile(name)
		return err
	}
	if err := syncFile(tmp); err != nil {
		tmp.Close()
		removeFile(name)
		return err
	}
	if err := closeFile(tmp); err != nil {
		removeFile(name)
		return err
	}
	if err := linkFile(name, path); err != nil {
		removeFile(name)
		return err
	}
	removeFile(name) // best effort: the data is in place under its final name
	d, err := openDir(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return syncFile(d)
}

// saveManifest writes the manifest and reads it back: only a file that holds
// exactly the bytes meant, with mode 0600, lets the deletion go on.
func saveManifest(path string, m *manifest) error {
	want, err := m.encode()
	if err != nil {
		return fmt.Errorf("encode manifest: %w", err)
	}
	if err := writeManifestFile(path, want); err != nil {
		return fmt.Errorf("write manifest %s: %w", path, err)
	}
	got, err := readFile(path)
	if err != nil {
		return fmt.Errorf("read back manifest %s: %w", path, err)
	}
	fi, err := statFile(path)
	if err != nil {
		return fmt.Errorf("read back manifest %s: %w", path, err)
	}
	if !bytes.Equal(got, want) || fi.Mode().Perm() != 0o600 {
		removeFile(path)
		return fmt.Errorf("manifest %s does not read back identically (mode %v): removed it", path, fi.Mode().Perm())
	}
	// the bytes restore will read must pass the checks restore applies
	if _, err := decodeManifest(got, path); err != nil {
		removeFile(path)
		return fmt.Errorf("manifest %s would be refused by restore: %w: removed it", path, err)
	}
	return nil
}

type backupOpts struct {
	shelveOpts
	Manifest string
}

func backupCmd(cloud *string) *cobra.Command {
	var o backupOpts
	c := &cobra.Command{
		Use:   "backup",
		Short: "write a manifest, keep the root disk as an image, then DELETE one server (volumes and image kept) to free its project quota; dry run unless --confirm",
		Long: "Backup frees a server's cores and ram on a cloud where shelving does not (Nova counts a shelved server unless the operator set\n" +
			"[quota] count_usage_from_placement). It writes a JSON manifest (flavor, keypair, security groups, networks and fixed IPs, metadata,\n" +
			"attached volumes with their devices, availability zone, root image) durably with mode 0600, keeps the root disk as an image, and\n" +
			"only then deletes the server, keeping its volumes. Only a SHUTOFF or a SHELVED_OFFLOADED server is accepted: stop a running\n" +
			"server first (a snapshot of a running disk is not consistent and its memory is lost). A SHUTOFF server is snapshotted and the image\n" +
			"waited on until active; a SHELVED_OFFLOADED server reuses its shelve image (the image named <name>-shelved that says it belongs\n" +
			"to this server), which backup PROTECTS before the deletion because Nova's delete of a shelved server removes it otherwise, and\n" +
			"checks again after. It refuses BEFORE any deletion when a volume has delete_on_termination set (or Nova cannot say: it needs\n" +
			"compute microversion 2.79), when the image is not active or is empty or has no checksum (its size and checksum go into the manifest\n" +
			"and are compared again after the deletion), when the flavor has an ephemeral or swap disk, when the server or its\n" +
			"volumes changed while the snapshot ran, when the manifest does not read back identically and pass restore's checks, and for a\n" +
			"server that boots from a volume. The manifest path may not be under " + strings.Join(volatileBase, ", ") + " or $TMPDIR (compared\n" +
			"without regard to case), and an existing file is never overwritten. The server's status AND its Nova task\n" +
			"(OS-EXT-STS:task_state, which must be empty) are read at the start, again after the snapshot, and once more right before the DELETE,\n" +
			"where the server is also described again and compared to the manifest (a volume attached meanwhile, which Nova does with no task, is\n" +
			"refused); the image must say it was made from this server (instance_uuid), as restore requires. The API has no compare-and-delete,\n" +
			"so a start sent between that last read and the DELETE is not caught (a window of a request round trip, not a guaranteed few\n" +
			"milliseconds), and neither is a start followed by a stop that both happen after the image upload ends: do not start or unshelve the\n" +
			"server while backup runs. The image is PROTECTED before the delete (a snapshot too): a backup that stops afterwards, and a\n" +
			"finished one, leave it protected, so unprotect it with the image service before deleting it. A cloud whose image service reports no checksum\n" +
			"(some Ceph/RBD setups) has every backup refused, safely. NOT KEPT: floating\n" +
			"IPs, user data, tags, server groups and scheduler hints, config drive, the server description, port settings (security groups of\n" +
			"the port, MAC, QoS), ephemeral and swap disks, and the content of memory; a port with several fixed IPs on one network comes\n" +
			"back as one port per IP. The project's cores and ram in use are printed before and after.\n" +
			"Undo with osvm server restore. Nova API: https://docs.openstack.org/api-ref/compute/#create-image-createimage-action and #delete-server",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			if err := o.validate("backed up"); err != nil {
				return err
			}
			return backup(cmd.Context(), *cloud, o, cmd.OutOrStdout())
		},
	}
	f := c.Flags()
	f.StringVar(&o.ID, "server-id", "", "server id (exact, required)")
	f.StringVar(&o.Name, "server-name", "", "server name (exact, required, must match the id's server)")
	f.StringVar(&o.Manifest, "manifest", "", "manifest file to write (required; durable directory, never overwritten)")
	f.BoolVar(&o.Confirm, "confirm", false, "act; without it the plan is printed and nothing is created or deleted")
	f.BoolVar(&o.Wait, "wait", false, "after the deletion wait until the server is gone, bounded by --timeout")
	f.DurationVar(&o.Timeout, "timeout", 10*time.Minute, "bound of each wait (the snapshot always is waited on)")
	return c
}

// quotaUsage is the project's cores and ram in use.
type quotaUsage struct {
	cores, ram int
	err        error
}

func readUsage(ctx context.Context, c *clients) quotaUsage {
	d, err := cquotas.GetDetail(ctx, c.compute, projectID(c.provider)).Extract()
	if err != nil {
		return quotaUsage{err: err}
	}
	return quotaUsage{cores: d.Cores.InUse, ram: d.RAM.InUse}
}

func printUsage(w io.Writer, when string, u quotaUsage) {
	if u.err != nil {
		fmt.Fprintf(w, "quota %s: project cores and ram in use not measured (a read failed)\n", when)
		return
	}
	fmt.Fprintf(w, "quota %s: project cores in use %d, ram in use %d MB\n", when, u.cores, u.ram)
}

// rootImage is the image that holds the root disk, and how it is obtained.
type rootImage struct {
	id, name string
	snapshot bool // to create: the server is not offloaded
}

func backup(ctx context.Context, cloud string, o backupOpts, w io.Writer) error {
	path, err := manifestTarget(o.Manifest)
	if err != nil {
		return err
	}
	c, err := connect(ctx, cloud)
	if err != nil {
		return err
	}
	srv, err := findServer(ctx, c, o.ID, o.Name)
	if err != nil {
		return err
	}
	if srv.TaskState != "" {
		return fmt.Errorf("server %s has a task in progress (OS-EXT-STS:task_state %q, status %s): wait until it ends, then try again", srv.Name, srv.TaskState, srv.Status)
	}
	fmt.Fprintln(w, "project:", projectName(c.provider))
	m, err := describeServer(ctx, c, srv)
	if err != nil {
		return err
	}
	root, err := pickRootImage(ctx, c, srv)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "plan: back up server %s id=%s status=%s to manifest %s\n", srv.Name, srv.ID, srv.Status, path)
	fmt.Fprintf(w, "plan: flavor=%s keypair=%s security-groups=%s volumes kept=%d\n", m.FlavorID, m.Keypair, strings.Join(m.SecurityGroups, ","), len(m.Volumes))
	if root.snapshot {
		fmt.Fprintf(w, "plan: snapshot the root disk to a private image %s, wait until it is active\n", root.name)
	} else {
		fmt.Fprintf(w, "plan: reuse the shelve image %s id=%s (active)\n", root.name, root.id)
	}
	fmt.Fprintf(w, "plan: DELETE server %s id=%s (its volumes and the image are kept)\n", srv.Name, srv.ID)
	if !o.Confirm {
		fmt.Fprintln(w, "dry run: nothing created or deleted; pass --confirm to act")
		return nil
	}
	before := readUsage(ctx, c)
	printUsage(w, "before", before)
	if root.snapshot {
		id, err := servers.CreateImage(ctx, c.compute, srv.ID, servers.CreateImageOpts{Name: root.name}).ExtractImageID()
		if err != nil {
			return fmt.Errorf("snapshot %s: %w (nothing deleted)", srv.Name, err)
		}
		root.id = id
		fmt.Fprintf(w, "snapshot started: image %s id=%s\n", root.name, id)
	}
	ready, err := waitBackupImage(ctx, c, root.id, o.Timeout)
	if err != nil {
		return fmt.Errorf("%w (nothing deleted; image %s is kept)", err, root.id)
	}
	// restore refuses an image that does not say it was made from this server:
	// refuse it now, while the server is still there.
	if _, err := ownedImage(ready, srv); err != nil {
		return fmt.Errorf("%w (restore would refuse it; nothing deleted; image %s is kept)", err, root.id)
	}
	m.ImageID, m.ImageName = root.id, root.name
	m.ImageSize, m.ImageChecksum = ready.SizeBytes, imageHash(ready)
	// The server may have changed while the snapshot ran: read it and its
	// volumes again and refuse unless they still say what the manifest says.
	again, err := findServer(ctx, c, o.ID, o.Name)
	if err != nil {
		return fmt.Errorf("read the server again before deleting it: %w (nothing deleted)", err)
	}
	differs, err := differsFromManifest(ctx, c, again, m)
	if err != nil {
		return fmt.Errorf("read the server again before deleting it: %w (nothing deleted)", err)
	}
	if differs {
		return fmt.Errorf("server %s changed while it was being backed up (its description or its volumes differ from the manifest): refusing, nothing deleted", srv.Name)
	}
	if again.Status != srv.Status {
		return fmt.Errorf("server %s was %s and is now %s: refusing, nothing deleted", srv.Name, srv.Status, again.Status)
	}
	if again.TaskState != "" {
		return fmt.Errorf("server %s has a task in progress (OS-EXT-STS:task_state %q, status %s) since the backup began: refusing, nothing deleted", srv.Name, again.TaskState, again.Status)
	}
	// Nova's delete removes the shelve image of a shelved server; a protected
	// image survives it. Say so to the image service before the delete, and do
	// the same for the snapshot of a stopped server, so that nothing the delete
	// or a later cleanup does can remove the only copy of the disk.
	kind := "backup"
	if !root.snapshot {
		kind = "shelve"
	}
	img, err := images.Update(ctx, c.image, root.id, images.UpdateOpts{images.ReplaceImageProtected{NewProtected: true}}).Extract()
	if err != nil {
		return fmt.Errorf("protect the %s image %s: %w (nothing deleted)", kind, root.id, err)
	}
	if !img.Protected {
		return fmt.Errorf("the %s image %s is not protected after the request: refusing, nothing deleted", kind, root.id)
	}
	fmt.Fprintf(w, "%s image protected: %s\n", kind, root.id)
	if err := saveManifest(path, m); err != nil {
		return fmt.Errorf("%w (nothing deleted)", err)
	}
	fmt.Fprintf(w, "manifest written: %s\n", path)
	// The last look: the API has no compare-and-delete, so the window between
	// this read and the DELETE is what remains of the race with a start.
	last, err := findServer(ctx, c, o.ID, o.Name)
	if err != nil {
		return fmt.Errorf("read the server just before deleting it: %w (nothing deleted; image %s kept%s)", err, root.id, discardManifest(path))
	}
	if last.Status != srv.Status {
		return fmt.Errorf("server %s was %s and is now %s just before the delete: refusing, nothing deleted (image %s kept%s)", srv.Name, srv.Status, last.Status, root.id, discardManifest(path))
	}
	if last.TaskState != "" {
		return fmt.Errorf("server %s has a task in progress (OS-EXT-STS:task_state %q, status %s) just before the delete: refusing, nothing deleted (image %s kept%s)", srv.Name, last.TaskState, last.Status, root.id, discardManifest(path))
	}
	// Nova attaches a volume to a stopped or offloaded server with no task_state:
	// only the description and the volumes tell it.
	lastDiffers, err := differsFromManifest(ctx, c, last, m)
	if err != nil {
		return fmt.Errorf("describe the server just before deleting it: %w (nothing deleted; image %s kept%s)", err, root.id, discardManifest(path))
	}
	if lastDiffers {
		return fmt.Errorf("server %s differs from the manifest (its description or its volumes) just before the delete: refusing, nothing deleted (image %s kept%s)", srv.Name, root.id, discardManifest(path))
	}
	if err := servers.Delete(ctx, c.compute, srv.ID).ExtractErr(); err != nil {
		return fmt.Errorf("delete server %s: %w (the manifest %s and the image %s are kept)", srv.Name, err, path, root.id)
	}
	fmt.Fprintf(w, "delete sent: %s id=%s\n", srv.Name, srv.ID)
	kept, err := images.Get(ctx, c.image, root.id).Extract()
	if err != nil {
		return fmt.Errorf("THE SERVER IS DELETED and image %s cannot be read: %w (manifest %s)", root.id, err, path)
	}
	if kept.Status != images.ImageStatusActive {
		return fmt.Errorf("THE SERVER IS DELETED and image %s is %q, not active (manifest %s)", root.id, kept.Status, path)
	}
	if kept.SizeBytes != m.ImageSize || imageHash(kept) != m.ImageChecksum {
		return fmt.Errorf("THE SERVER IS DELETED and image %s is no longer what the manifest says (size %d, checksum %q; manifest %d, %q) (manifest %s)", root.id, kept.SizeBytes, imageHash(kept), m.ImageSize, m.ImageChecksum, path)
	}
	if o.Wait {
		if err := waitGone(ctx, o.Timeout, "server "+srv.Name, func(ctx context.Context) error {
			return servers.Get(ctx, c.compute, srv.ID).Err
		}); err != nil {
			return err
		}
		fmt.Fprintf(w, "server deleted: %s id=%s\n", srv.Name, srv.ID)
	} else {
		fmt.Fprintln(w, "deletion not awaited: pass --wait for a settled quota reading")
	}
	printUsage(w, "after", readUsage(ctx, c))
	fmt.Fprintf(w, "backed up: restore with: osvm server restore --manifest %s --confirm --wait\n", path)
	return nil
}

// discardManifest removes the manifest of a backup that stopped before the
// delete (the server still exists, and a left file would block the next try);
// it returns the words to add to the error.
func discardManifest(path string) string {
	if err := removeFile(path); err != nil {
		return fmt.Sprintf("; manifest %s could not be removed: %v", path, err)
	}
	return "; manifest removed"
}

// describeServer reads everything restore needs from the server; it changes
// nothing, and refuses a server that backup would turn into data loss.
// differsFromManifest describes the server s again and reports whether it
// still says what the manifest m says (attachments included).
func differsFromManifest(ctx context.Context, c *clients, s servers.Server, m *manifest) (bool, error) {
	fresh, err := describeServer(ctx, c, s)
	if err != nil {
		return false, err
	}
	fresh.Created, fresh.ImageID, fresh.ImageName = m.Created, m.ImageID, m.ImageName
	fresh.ImageSize, fresh.ImageChecksum = m.ImageSize, m.ImageChecksum
	return !reflect.DeepEqual(fresh, m), nil
}

func describeServer(ctx context.Context, c *clients, srv servers.Server) (*manifest, error) {
	if srv.Image == nil {
		return nil, fmt.Errorf("server %s boots from a volume: its root disk is a volume, not an image, and backup does not handle that: refusing", srv.Name)
	}
	flavor, _ := srv.Flavor["id"].(string)
	m := &manifest{
		Version: manifestVersion, Created: time.Now().UTC().Format(time.RFC3339), Project: projectID(c.provider),
		Server: manifestServer{ID: srv.ID, Name: srv.Name}, Zone: srv.AvailabilityZone, FlavorID: flavor, Keypair: srv.KeyName,
		Metadata: srv.Metadata, Volumes: []manifestVolume{},
	}
	if m.Metadata == nil {
		m.Metadata = map[string]string{}
	}
	if flavor == "" {
		return nil, fmt.Errorf("server %s: Nova gives no flavor id: refusing", srv.Name)
	}
	fl, err := flavors.Get(ctx, c.compute, flavor).Extract()
	if err != nil {
		return nil, fmt.Errorf("flavor %s of server %s: %w", flavor, srv.Name, err)
	}
	if fl.Ephemeral > 0 {
		return nil, fmt.Errorf("flavor %s of server %s has a %d GB ephemeral disk, which backup does not keep: refusing", flavor, srv.Name, fl.Ephemeral)
	}
	if fl.Swap > 0 {
		return nil, fmt.Errorf("flavor %s of server %s has a %d MB swap disk, which backup does not keep: refusing", flavor, srv.Name, fl.Swap)
	}
	for _, g := range srv.SecurityGroups {
		if n, _ := g["name"].(string); n != "" {
			m.SecurityGroups = append(m.SecurityGroups, n)
		}
	}
	nets, err := serverNetworks(ctx, c, srv)
	if err != nil {
		return nil, err
	}
	m.Networks = nets
	vols, err := attachedVolumes(ctx, c, srv)
	if err != nil {
		return nil, err
	}
	m.Volumes = vols
	// Refuse now what restore would refuse later, with the one check restore
	// uses. The image id is only known once the snapshot exists: stand in for it.
	probe := *m
	probe.ImageID, probe.ImageSize, probe.ImageChecksum = "pending", 1, "pending"
	if err := probe.check(); err != nil {
		return nil, fmt.Errorf("server %s: %w: refusing", srv.Name, err)
	}
	return m, nil
}

// serverNetworks lists the server's networks with their fixed IPv4 addresses;
// Nova names the networks, the boot request needs their ids.
func serverNetworks(ctx context.Context, c *clients, srv servers.Server) ([]manifestNet, error) {
	var names []string
	for n := range srv.Addresses {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []manifestNet
	for _, name := range names {
		ns, err := collect(ctx, networks.List(c.network, networks.ListOpts{Name: name}), networks.ExtractNetworks)
		if err != nil || len(ns) != 1 {
			return nil, fmt.Errorf("network %q of server %s: want exactly one, got %d (%v)", name, srv.Name, len(ns), err)
		}
		var ips []string
		list, _ := srv.Addresses[name].([]any)
		for _, e := range list {
			a, _ := e.(map[string]any)
			addr, _ := a["addr"].(string)
			if t, _ := a["OS-EXT-IPS:type"].(string); t != "fixed" {
				continue
			}
			if p, err := netip.ParseAddr(addr); err == nil && p.Is4() {
				ips = append(ips, addr)
			}
		}
		if len(ips) == 0 {
			ips = []string{""}
		}
		for _, ip := range ips {
			out = append(out, manifestNet{Name: name, ID: ns[0].ID, FixedIP: ip})
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("server %s has no network address: refusing", srv.Name)
	}
	return out, nil
}

// attachedVolumes reads the attachments at microversion 2.79 and refuses any
// whose delete_on_termination is true or unknown: the deletion would destroy
// that volume. The listing must also agree with the server's own list.
func attachedVolumes(ctx context.Context, c *clients, srv servers.Server) ([]manifestVolume, error) {
	cc := *c.compute
	cc.Microversion = volAttachMicroversion
	as, err := collect(ctx, volumeattach.List(&cc, srv.ID), volumeattach.ExtractVolumeAttachments)
	if err != nil {
		return nil, fmt.Errorf("list the volume attachments of server %s: %w", srv.Name, err)
	}
	out := []manifestVolume{}
	var seen []string
	for _, a := range as {
		if a.DeleteOnTermination == nil {
			return nil, fmt.Errorf("volume %s of server %s: Nova does not say delete_on_termination (microversion %s needed): refusing, the deletion might destroy it", a.VolumeID, srv.Name, volAttachMicroversion)
		}
		if *a.DeleteOnTermination {
			return nil, fmt.Errorf("volume %s of server %s has delete_on_termination=true: the deletion would destroy it: refusing", a.VolumeID, srv.Name)
		}
		dev := ""
		if deviceRE.MatchString(a.Device) {
			dev = a.Device
		}
		out = append(out, manifestVolume{ID: a.VolumeID, Device: dev})
		seen = append(seen, a.VolumeID)
	}
	var claimed []string
	for _, v := range srv.AttachedVolumes {
		claimed = append(claimed, v.ID)
	}
	slices.Sort(seen)
	slices.Sort(claimed)
	if !slices.Equal(seen, claimed) {
		return nil, fmt.Errorf("server %s: the attachment listing %v and the server's volumes %v differ: refusing", srv.Name, seen, claimed)
	}
	return out, nil
}

// pickRootImage decides how the root disk is kept; for an offloaded server it
// finds the shelve image and checks it is active now.
func pickRootImage(ctx context.Context, c *clients, srv servers.Server) (rootImage, error) {
	switch srv.Status {
	case statusOffloaded:
		img, err := shelveImage(ctx, c, srv)
		if err != nil {
			return rootImage{}, err
		}
		if img.Status != images.ImageStatusActive {
			return rootImage{}, fmt.Errorf("shelve image %s of %s is %q, not active: refusing", img.ID, srv.Name, img.Status)
		}
		if err := imageSound(img); err != nil {
			return rootImage{}, fmt.Errorf("shelve image of %s: %w: refusing", srv.Name, err)
		}
		return rootImage{id: img.ID, name: img.Name}, nil
	case "SHUTOFF":
		return rootImage{name: srv.Name + "-backup-" + time.Now().UTC().Format("20060102-150405"), snapshot: true}, nil
	}
	return rootImage{}, fmt.Errorf("server %s is %s: backup takes a SHUTOFF server (stop it first: a snapshot of a running disk is not consistent, and its memory is lost) or a SHELVED_OFFLOADED one (it reuses its shelve image)", srv.Name, srv.Status)
}

// shelveImage finds the image Nova made when it shelved srv: the one image
// named <name>-shelved that says it belongs to this server (instance_uuid). The
// shelved_image_id metadata is only a user-visible property, not Nova's own
// record, so it is never trusted to pick an image (an older snapshot of the
// same server would carry the same instance_uuid): when it is set it must name
// that very image, else the two disagree and the backup refuses.
func shelveImage(ctx context.Context, c *clients, srv servers.Server) (*images.Image, error) {
	is, err := collect(ctx, images.List(c.image, images.ListOpts{Name: srv.Name + "-shelved"}), images.ExtractImages)
	if err != nil {
		return nil, err
	}
	var mine []*images.Image
	for i := range is {
		if is[i].Name != srv.Name+"-shelved" {
			continue
		}
		if _, err := ownedImage(&is[i], srv); err != nil {
			continue
		}
		mine = append(mine, &is[i])
	}
	if len(mine) != 1 {
		return nil, fmt.Errorf("server %s: want exactly one image named %q that belongs to it, found %d: refusing", srv.Name, srv.Name+"-shelved", len(mine))
	}
	if id := srv.Metadata["shelved_image_id"]; id != "" {
		if !serverIDPattern.MatchString(id) {
			return nil, fmt.Errorf("shelved_image_id %q of %s is not an id: refusing", id, srv.Name)
		}
		if _, err := images.Get(ctx, c.image, id).Extract(); err != nil {
			return nil, fmt.Errorf("shelved_image_id %s of %s cannot be read: %w: refusing", id, srv.Name, err)
		}
		if id != mine[0].ID {
			return nil, fmt.Errorf("shelved_image_id of %s says %s but the image named %q that belongs to it is %s: refusing (which one holds the disk is unknown)", srv.Name, id, srv.Name+"-shelved", mine[0].ID)
		}
	}
	return mine[0], nil
}

// imageHash is the checksum the image service reports: the v2 checksum, else
// the multihash value.
func imageHash(img *images.Image) string {
	if img.Checksum != "" {
		return img.Checksum
	}
	h, _ := img.Properties["os_hash_value"].(string)
	return h
}

// imageSound says whether an image can stand for a root disk: active, not
// empty, and carrying a checksum (an active image of size 0 is what an
// interrupted upload can leave, and a restore from it boots nothing).
func imageSound(img *images.Image) error {
	if img.Status != images.ImageStatusActive {
		return fmt.Errorf("image %s is %q, not active", img.ID, img.Status)
	}
	if img.SizeBytes <= 0 {
		return fmt.Errorf("image %s is active but empty (size %d): it cannot hold a root disk", img.ID, img.SizeBytes)
	}
	if imageHash(img) == "" {
		return fmt.Errorf("image %s is active but carries no checksum: its content cannot be verified", img.ID)
	}
	return nil
}

func ownedImage(img *images.Image, srv servers.Server) (*images.Image, error) {
	if img.Properties["instance_uuid"] != srv.ID {
		return nil, fmt.Errorf("image %s does not say it belongs to server %s: refusing", img.ID, srv.ID)
	}
	return img, nil
}

// waitBackupImage polls the image until it is active; a terminal bad status
// ends the wait at once.
func waitBackupImage(ctx context.Context, c *clients, id string, timeout time.Duration) (*images.Image, error) {
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	last := ""
	for {
		img, err := images.Get(dctx, c.image, id).Extract()
		if err == nil {
			last = string(img.Status)
			switch img.Status {
			case images.ImageStatusActive:
				if err := imageSound(img); err != nil {
					return nil, err
				}
				return img, nil
			case images.ImageStatusKilled, images.ImageStatusDeleted, images.ImageStatusDeactivated:
				return nil, fmt.Errorf("image %s is %s, not active", id, img.Status)
			}
		} else if gophercloud.ResponseCodeIs(err, 404) {
			return nil, fmt.Errorf("image %s does not exist (404)", id)
		}
		select {
		case <-dctx.Done():
			return nil, fmt.Errorf("timeout after %s: image %s is %q, not active", timeout, id, last)
		case <-time.After(shelvePoll):
		}
	}
}
