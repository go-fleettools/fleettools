package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/snapshots"
	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumes"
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

// connectBounded is connect with every answer bounded to maxAPIBody.
func connectBounded(ctx context.Context, cloud string) (*clients, error) {
	c, err := connect(ctx, cloud)
	if err != nil {
		return nil, err
	}
	if c.volume == nil {
		return nil, errors.New("the project has no block storage service")
	}
	next := c.provider.HTTPClient.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	c.provider.HTTPClient.Transport = boundedTransport{next}
	return c, nil
}

// waitStatus polls get until it reports want. A status starting with "error"
// fails at once; so does the bound, saying what is still there.
func waitStatus(ctx context.Context, what string, timeout time.Duration, want string, get func(context.Context) (string, error)) error {
	deadline := volNow().Add(timeout)
	last := ""
	for {
		st, err := get(ctx)
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		last = st
		if st == want {
			return nil
		}
		if strings.HasPrefix(st, "error") {
			return fmt.Errorf("%s ended in status %s", what, st)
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
			return volumeFromImageCLI(cmd.Context(), *cloud, image, name, size, timeout, cmd.OutOrStdout())
		},
	}
	f := c.Flags()
	f.StringVar(&image, "image", "", "image id (imageRef)")
	f.StringVar(&name, "name", "", "volume name")
	f.IntVar(&size, "size-gb", 0, "volume size in GiB")
	f.DurationVar(&timeout, "timeout", 30*time.Minute, "give up waiting after this long; the volume is then kept")
	return c
}

func volumeFromImageCLI(ctx context.Context, cloud, image, name string, size int, timeout time.Duration, w io.Writer) error {
	c, err := connectBounded(ctx, cloud)
	if err != nil {
		return err
	}
	start := volNow()
	v, err := volumes.Create(ctx, c.volume, volumes.CreateOpts{Size: size, Name: name, ImageID: image}, nil).Extract()
	if err != nil {
		return fmt.Errorf("create volume from image %s: %w", image, err)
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
		fmt.Fprintf(w, "volume id=%s not available; it is kept, nothing was deleted\n", v.ID)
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
			return volumeSnapshot(cmd.Context(), *cloud, volume, name, timeout, cmd.OutOrStdout())
		},
	}
	f := c.Flags()
	f.StringVar(&volume, "volume", "", "volume id")
	f.StringVar(&name, "name", "", "snapshot name")
	f.DurationVar(&timeout, "timeout", 30*time.Minute, "give up waiting after this long; the snapshot is then kept")
	return c
}

func volumeSnapshot(ctx context.Context, cloud, volume, name string, timeout time.Duration, w io.Writer) error {
	c, err := connectBounded(ctx, cloud)
	if err != nil {
		return err
	}
	v, err := volumes.Get(ctx, c.volume, volume).Extract()
	if err != nil {
		return fmt.Errorf("volume %s: %w", volume, err)
	}
	if v.Status != "available" {
		return fmt.Errorf("volume %s is %s: only an available volume is snapshotted", v.ID, v.Status)
	}
	start := volNow()
	s, err := snapshots.Create(ctx, c.volume, snapshots.CreateOpts{VolumeID: v.ID, Name: name, Force: false}).Extract()
	if err != nil {
		return fmt.Errorf("snapshot volume %s: %w", v.ID, err)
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
		fmt.Fprintf(w, "snapshot id=%s not available; it is kept, nothing was deleted\n", s.ID)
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
