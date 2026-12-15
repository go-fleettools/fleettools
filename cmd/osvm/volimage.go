package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/snapshots"
	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumes"
	"github.com/gophercloud/gophercloud/v2/openstack/image/v2/images"
	"github.com/gophercloud/gophercloud/v2/pagination"
	"github.com/spf13/cobra"
)

// volPoll is the interval between two looks at a volume or snapshot, volNow the
// clock and volSleep the wait; variables so a test runs in milliseconds.
var (
	volPoll  = 10 * time.Second
	volNow   = time.Now
	volSleep = func(ctx context.Context, d time.Duration) error {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			return nil
		}
	}
)

// maxAPIBody bounds one API answer read by these verbs: the services are
// trusted to authenticate, not to be well behaved.
const maxAPIBody = 4 << 20

var errBodyTooLarge = errors.New("the service answer is larger than the bound")

// limitedBody fails a read past its bound instead of truncating it silently.
type limitedBody struct {
	io.ReadCloser
	left int64
}

func (b *limitedBody) Read(p []byte) (int, error) {
	if b.left < 0 {
		return 0, errBodyTooLarge
	}
	if int64(len(p)) > b.left+1 {
		p = p[:b.left+1]
	}
	n, err := b.ReadCloser.Read(p)
	b.left -= int64(n)
	if b.left < 0 {
		return 0, errBodyTooLarge
	}
	return n, err
}

type boundedTransport struct{ next http.RoundTripper }

func (t boundedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(r)
	if err == nil && resp.Body != nil {
		resp.Body = &limitedBody{ReadCloser: resp.Body, left: maxAPIBody}
	}
	return resp, err
}

// requestTimeout is the default bound of one request of a bounded client.
const requestTimeout = 5 * time.Minute

// maxListPages bounds the pages a listing may follow: a service that serves a
// next link for ever must end in a refusal, not in an endless run.
const maxListPages = 50

// collectCapped is collect that refuses past maxListPages pages.
func collectCapped[T any](ctx context.Context, p pagination.Pager, extract func(pagination.Page) ([]T, error)) ([]T, error) {
	var all []T
	pages := 0
	err := p.EachPage(ctx, func(_ context.Context, pg pagination.Page) (bool, error) {
		if pages++; pages > maxListPages {
			return false, fmt.Errorf("the listing has more than %d pages: refusing to follow it further", maxListPages)
		}
		items, err := extract(pg)
		if err != nil {
			return false, err
		}
		all = append(all, items...)
		return true, nil
	})
	return all, err
}

// cleanText makes an API-controlled text safe to print: a control character
// (a line break, an escape sequence) is shown escaped, never acted on.
func cleanText(s string) string {
	if utf8.ValidString(s) && strings.IndexFunc(s, isControlRune) < 0 {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n == 1:
			// a raw byte that is not UTF-8 (0x9b is a C1 CSI to some terminals)
			fmt.Fprintf(&b, "\\x%02x", s[i])
		case isControlRune(r):
			fmt.Fprintf(&b, "\\u%04x", r)
		default:
			b.WriteString(s[i : i+n])
		}
		i += n
	}
	return b.String()
}

// maxErrText bounds an error printed for a person: a service can answer megabytes.
const maxErrText = 8 << 10

// capText cuts s at maxErrText bytes (on a rune boundary) and says so.
func capText(s string) string {
	if len(s) <= maxErrText {
		return s
	}
	n := maxErrText
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "...(truncated, " + strconv.Itoa(len(s)-n) + " bytes more)"
}

// isControlRune: a C0 or C1 control, a line or paragraph separator, or a format
// character (bidirectional override, zero-width, byte order mark).
func isControlRune(r rune) bool {
	return r < 0x20 || (r >= 0x7f && r <= 0x9f) || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Cf, r)
}

// q renders an API value on a line a caller parses: unchanged when it is one
// plain token, quoted otherwise, so it cannot forge a field or a line.
func q(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool { return r <= ' ' || r == '"' || r == '\\' || r >= 0x7f }) < 0 {
		return s
	}
	return strconv.Quote(s)
}

// connectBounded is connect with every answer bounded to maxAPIBody.
func connectBounded(ctx context.Context, cloud string) (*clients, error) {
	return connectBoundedTimeout(ctx, cloud, requestTimeout)
}

// connectBoundedTimeout bounds the sign-in too: the HTTP client (answer bound
// and per-request timeout) is in place before keystone is asked, so a keystone
// that hangs or answers without end ends in a refusal.
func connectBoundedTimeout(ctx context.Context, cloud string, timeout time.Duration) (*clients, error) {
	c, err := connectWith(ctx, cloud, &http.Client{Transport: boundedTransport{http.DefaultTransport}, Timeout: timeout})
	if err != nil {
		return nil, err
	}
	if c.volume == nil {
		return nil, errors.New("the project has no block storage service")
	}
	return c, nil
}

// maxTransient is how many failed looks in a row end a wait.
const maxTransient = 5

// transient says whether a failed look is worth another try: a 5xx or an error
// below HTTP (the network). A 4xx, a bound hit or a cancelled context is not.
func transient(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errBodyTooLarge) {
		return false
	}
	var pm *portMoved
	if errors.As(err, &pm) {
		return false
	}
	var rc interface{ GetStatusCode() int }
	if errors.As(err, &rc) {
		return rc.GetStatusCode() >= 500
	}
	return true
}

// waitStatus polls get until it reports want. A status starting with "error"
// fails at once; so does the bound, saying what is still there.
//
// A transient failure of one look (a 5xx or a network error) is tolerated up to
// maxTransient in a row; a 4xx, an oversized answer or a cancelled context
// fails at once.
func waitStatus(ctx context.Context, what string, timeout time.Duration, want string, get func(context.Context) (string, error)) error {
	// the bound holds for every request too, not only between the looks
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	deadline := volNow().Add(timeout)
	last := "unknown"
	fails := 0
	for {
		st, err := get(ctx)
		if err != nil {
			if fails++; fails >= maxTransient || !transient(err) {
				return fmt.Errorf("%s: %w", what, err)
			}
		} else {
			fails = 0
			last = st
			if st == want {
				return nil
			}
			if strings.HasPrefix(st, "error") {
				return fmt.Errorf("%s ended in status %s", what, st)
			}
		}
		if !volNow().Before(deadline) {
			return fmt.Errorf("%s still %s after %s", what, last, timeout)
		}
		if err := volSleep(ctx, volPoll); err != nil {
			return fmt.Errorf("%s still %s: %w", what, last, err)
		}
	}
}

func volumeFromImageCmd(cloud *string) *cobra.Command {
	var image, name string
	var size int
	var timeout time.Duration
	c := &cobra.Command{
		Use:   "volume-from-image",
		Short: "create a Cinder volume from an image and wait until it is available (prints the elapsed time)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			if image == "" || name == "" || size <= 0 {
				return errors.New("--image, --name and a positive --size-gb are required")
			}
			if timeout <= 0 {
				return errors.New("--timeout must be positive")
			}
			return volumeFromImageCLI(cmd.Context(), *cloud, image, name, size, timeout, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	f := c.Flags()
	f.StringVar(&image, "image", "", "image id (imageRef)")
	f.StringVar(&name, "name", "", "volume name")
	f.IntVar(&size, "size-gb", 0, "volume size in GiB")
	f.DurationVar(&timeout, "timeout", 30*time.Minute, "give up waiting after this long; the volume is then kept")
	c.Long = concurrencyNote("volume")
	return c
}

// findVolume returns the one volume named name, nil when there is none, and
// refuses when several are: Cinder allows duplicate names, and guessing would
// wait on (or hand back) the wrong one. The name filter is also applied here.
func findVolume(ctx context.Context, c *clients, name string) (*volumes.Volume, error) {
	vs, err := collectCapped(ctx, volumes.List(c.volume, volumes.ListOpts{Name: name}), volumes.ExtractVolumes)
	if err != nil {
		return nil, fmt.Errorf("look up volume %q: %w", name, err)
	}
	var ids []string
	var found *volumes.Volume
	for i := range vs {
		if vs[i].Name == name {
			found = &vs[i]
			ids = append(ids, vs[i].ID)
		}
	}
	if len(ids) > 1 {
		return nil, fmt.Errorf("%d volumes are named %q (%s): refusing to pick one; delete or rename the extras", len(ids), name, strings.Join(ids, ", "))
	}
	return found, nil
}

// findSnapshot is findVolume for the snapshots of one volume.
func findSnapshot(ctx context.Context, c *clients, volume, name string) (*snapshots.Snapshot, error) {
	ss, err := collectCapped(ctx, snapshots.List(c.volume, snapshots.ListOpts{Name: name, VolumeID: volume}), snapshots.ExtractSnapshots)
	if err != nil {
		return nil, fmt.Errorf("look up snapshot %q of volume %s: %w", name, volume, err)
	}
	var ids []string
	var found *snapshots.Snapshot
	for i := range ss {
		if ss[i].Name == name && ss[i].VolumeID == volume {
			found = &ss[i]
			ids = append(ids, ss[i].ID)
		}
	}
	if len(ids) > 1 {
		return nil, fmt.Errorf("%d snapshots of volume %s are named %q (%s): refusing to pick one; delete or rename the extras", len(ids), volume, name, strings.Join(ids, ", "))
	}
	return found, nil
}

// reusable refuses an existing resource that cannot become available: one in
// error (a re-run must not pile a second one beside it) or in a state that is
// going away.
func reusable(what, id, status string, ok ...string) error {
	if strings.HasPrefix(status, "error") {
		return fmt.Errorf("%s %s is in status %s: delete it or choose another --name; nothing was created", what, id, status)
	}
	for _, s := range ok {
		if status == s {
			return nil
		}
	}
	return fmt.Errorf("%s %s is in status %s: not creating another; wait for it or choose another --name", what, id, status)
}

// concurrencyNote is the --help text both verbs share.
func concurrencyNote(what string) string {
	return "Idempotent by --name: an existing " + what + " of that name is reused, not duplicated.\n\n" +
		"Two runs started at the same time can each create a " + what + ", because Cinder cannot prevent it.\n" +
		"After creating, the verb lists by name again; if more than one carries the name it prints every id\n" +
		"to stderr and exits non-zero without deleting anything, and the next run refuses the duplicates."
}

// sourceMatches refuses a volume that cannot be confirmed to be the one asked for:
// reusing a stale volume after the image was rebuilt would exit 0 with the old
// contents. Cinder records the source in volume_image_metadata.image_id.
func sourceMatches(v *volumes.Volume, image string, size int) error {
	got, ok := v.VolumeImageMetadata["image_id"]
	if !ok {
		return fmt.Errorf("volume %s has no volume_image_metadata image_id: it cannot be confirmed to come from image %s; delete it or choose another --name", v.ID, image)
	}
	if got != image {
		return fmt.Errorf("volume %s was made from image %s, not %s: delete it or choose another --name", v.ID, got, image)
	}
	if v.Size < size {
		return fmt.Errorf("volume %s is %d GB, smaller than --size-gb %d: delete it or choose another --name", v.ID, v.Size, size)
	}
	return nil
}

func volumeFromImageCLI(ctx context.Context, cloud, image, name string, size int, timeout time.Duration, w, ew io.Writer) error {
	c, err := connectBounded(ctx, cloud)
	if err != nil {
		return err
	}
	start := volNow()
	v, err := findVolume(ctx, c, name)
	if err != nil {
		return err
	}
	if v != nil {
		if err := reusable("volume", v.ID, v.Status, "creating", "downloading", "available"); err != nil {
			return err
		}
		fmt.Fprintf(w, "volume %q already exists: id=%s status=%s; not creating another\n", name, v.ID, v.Status)
		if v.Status != "available" {
			// Cinder copies volume_image_metadata only after the image
			// download ends: wait first, then confirm the source.
			var g *volumes.Volume
			err := waitStatus(ctx, "volume "+v.ID, timeout, "available", func(ctx context.Context) (string, error) {
				var err error
				if g, err = volumes.Get(ctx, c.volume, v.ID).Extract(); err != nil {
					return "", err
				}
				return g.Status, nil
			})
			if err != nil {
				fmt.Fprintf(ew, "volume-from-image incomplete: volume %s is kept; nothing was deleted\n", v.ID)
				return err
			}
			v = g
		}
		if err := sourceMatches(v, image, size); err != nil {
			return err
		}
	} else {
		img, err := images.Get(ctx, c.image, image).Extract()
		if err != nil {
			return fmt.Errorf("image %s: %w", image, err)
		}
		if string(img.Status) != "active" {
			return fmt.Errorf("image %s is %s: only an active image can be a volume source", image, img.Status)
		}
		if img.MinDiskGigabytes > size {
			return fmt.Errorf("--size-gb %d is below the %d GB the image %s requires (min_disk)", size, img.MinDiskGigabytes, image)
		}
		v, err = volumes.Create(ctx, c.volume, volumes.CreateOpts{Size: size, Name: name, ImageID: image}, nil).Extract()
		if err != nil {
			return fmt.Errorf("create volume from image %s: %w", image, err)
		}
		// Cinder cannot make a create unique by name: a concurrent run may
		// have created its own. Nothing is deleted; the pipeline just stops.
		if _, err := findVolume(ctx, c, name); err != nil {
			fmt.Fprintf(ew, "volume-from-image: created volume %s; duplicate check failed: %v\n", v.ID, err)
			return fmt.Errorf("created volume %s: %w", v.ID, err)
		}
	}
	size = v.Size
	err = waitStatus(ctx, "volume "+v.ID, timeout, "available", func(ctx context.Context) (string, error) {
		g, err := volumes.Get(ctx, c.volume, v.ID).Extract()
		if err != nil {
			return "", err
		}
		size = g.Size
		return g.Status, nil
	})
	if err != nil {
		fmt.Fprintf(ew, "volume-from-image incomplete: volume %s is kept; nothing was deleted\n", v.ID)
		return err
	}
	fmt.Fprintf(w, "volume available: id=%s size=%dGB elapsed=%s\n", v.ID, size, volNow().Sub(start).Round(time.Millisecond))
	return nil
}

func volumeSnapshotCmd(cloud *string) *cobra.Command {
	var volume, name string
	var timeout time.Duration
	c := &cobra.Command{
		Use:   "volume-snapshot",
		Short: "snapshot one available Cinder volume and wait until the snapshot is available (prints the elapsed time)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			if volume == "" || name == "" {
				return errors.New("--volume and --name are required")
			}
			if timeout <= 0 {
				return errors.New("--timeout must be positive")
			}
			return volumeSnapshot(cmd.Context(), *cloud, volume, name, timeout, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	f := c.Flags()
	f.StringVar(&volume, "volume", "", "volume id")
	f.StringVar(&name, "name", "", "snapshot name")
	f.DurationVar(&timeout, "timeout", 30*time.Minute, "give up waiting after this long; the snapshot is then kept")
	c.Long = concurrencyNote("snapshot")
	return c
}

func volumeSnapshot(ctx context.Context, cloud, volume, name string, timeout time.Duration, w, ew io.Writer) error {
	c, err := connectBounded(ctx, cloud)
	if err != nil {
		return err
	}
	v, err := volumes.Get(ctx, c.volume, volume).Extract()
	if err != nil {
		return fmt.Errorf("volume %s: %w", volume, err)
	}
	start := volNow()
	s, err := findSnapshot(ctx, c, v.ID, name)
	if err != nil {
		return err
	}
	if s != nil {
		if err := reusable("snapshot", s.ID, s.Status, "creating", "available"); err != nil {
			return err
		}
		fmt.Fprintf(w, "snapshot %q of volume %s already exists: id=%s status=%s; not creating another\n", name, v.ID, s.ID, s.Status)
	} else {
		if v.Status != "available" {
			return fmt.Errorf("volume %s is %s: only an available volume is snapshotted", v.ID, v.Status)
		}
		s, err = snapshots.Create(ctx, c.volume, snapshots.CreateOpts{VolumeID: v.ID, Name: name, Force: false}).Extract()
		if err != nil {
			return fmt.Errorf("snapshot volume %s: %w", v.ID, err)
		}
		// see volumeFromImageCLI: a concurrent run may have created its own
		if _, err := findSnapshot(ctx, c, v.ID, name); err != nil {
			fmt.Fprintf(ew, "volume-snapshot: created snapshot %s; duplicate check failed: %v\n", s.ID, err)
			return fmt.Errorf("created snapshot %s: %w", s.ID, err)
		}
	}
	size := s.Size
	err = waitStatus(ctx, "snapshot "+s.ID, timeout, "available", func(ctx context.Context) (string, error) {
		g, err := snapshots.Get(ctx, c.volume, s.ID).Extract()
		if err != nil {
			return "", err
		}
		size = g.Size
		return g.Status, nil
	})
	if err != nil {
		fmt.Fprintf(ew, "volume-snapshot incomplete: snapshot %s is kept; nothing was deleted\n", s.ID)
		return err
	}
	fmt.Fprintf(w, "snapshot available: id=%s size=%dGB elapsed=%s\n", s.ID, size, volNow().Sub(start).Round(time.Millisecond))
	return nil
}

// snapshotIDs lists the snapshots of one volume. The filter is also applied
// here: a server that ignores ?volume_id= must not hide or invent a snapshot.
func snapshotIDs(ctx context.Context, c *clients, volume string) ([]string, error) {
	ss, err := collect(ctx, snapshots.List(c.volume, snapshots.ListOpts{VolumeID: volume}), snapshots.ExtractSnapshots)
	if err != nil {
		return nil, fmt.Errorf("list snapshots of volume %s: %w", volume, err)
	}
	var ids []string
	for _, s := range ss {
		if s.VolumeID == volume {
			ids = append(ids, s.ID)
		}
	}
	return ids, nil
}
