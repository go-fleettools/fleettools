package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/image/v2/imagedata"
	"github.com/gophercloud/gophercloud/v2/openstack/image/v2/images"
)

// sha256Property is the Glance property under which a source image records the
// SHA-256 of the file it was uploaded from, so a rerun can tell "this exact
// file is already there" from "a different file has the same name".
const sha256Property = "osvm_sha256"

// sourceImage is one file the Windows build needs in Glance: an installer ISO,
// the virtio driver ISO, or the answer-file ISO the tool itself builds.
type sourceImage struct {
	Name   string
	Path   string
	Format string            // Glance disk_format: iso or raw
	Props  map[string]string // extra Glance properties (hw_*, os_*)
	// MinDisk (GB) and MinRAM (MiB) make Nova refuse a flavor too small for the
	// image with an explicit error instead of a boot that never completes.
	MinDisk, MinRAM int
}

// hashFile returns the lowercase SHA-256 of a file and its size.
func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	return hashReader(f)
}

// openAndHash opens path and hashes it, returning the file still open so the
// caller can upload exactly what was hashed. The caller closes it on success.
func openAndHash(path string) (*os.File, string, int64, error) {
	f, err := os.Open(path)
	var sum string
	var n int64
	if err == nil {
		if sum, n, err = hashReader(f); err != nil {
			f.Close()
		}
	}
	if err != nil {
		return nil, "", 0, err
	}
	return f, sum, n, nil
}

func hashReader(r io.Reader) (string, int64, error) {
	h := sha256.New()
	n, err := io.Copy(h, r)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// afterHash is a test seam, run between hashing the source and uploading it.
var afterHash = func(*os.File) {}

// digestReader hashes what flows through it, so the digest of the bytes that
// were actually sent can be compared with the digest that was approved.
type digestReader struct {
	r io.Reader
	h hash.Hash
}

func (d *digestReader) Read(b []byte) (int, error) {
	n, err := d.r.Read(b)
	d.h.Write(b[:n])
	return n, err
}

// ensureSourceImage makes sure a private image named s.Name holds exactly the
// file at s.Path, and returns its id. An image of that name whose recorded
// SHA-256 matches is reused; one whose does not is refused, never overwritten
// or deleted: the person decides. wantSHA, when not empty, is checked against
// the file before anything is created.
func ensureSourceImage(ctx context.Context, c *clients, s sourceImage, wantSHA string, w io.Writer) (string, error) {
	// One open file serves both the hash and the upload: re-opening the path
	// would let the file be swapped between the two (CWE-367, time-of-check to
	// time-of-use), and the bytes sent would not be the bytes approved.
	f, sum, size, err := openAndHash(s.Path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", s.Path, err)
	}
	defer f.Close()
	fmt.Fprintf(w, "%s: sha256 %s, %d bytes\n", s.Path, sum, size)
	if wantSHA != "" && sum != wantSHA {
		return "", fmt.Errorf("%s: sha256 %s is not the expected %s", s.Path, sum, wantSHA)
	}
	have, err := collect(ctx, images.List(c.image, images.ListOpts{Name: s.Name}), images.ExtractImages)
	if err != nil {
		return "", fmt.Errorf("image list: %w", err)
	}
	if len(have) > 1 {
		return "", fmt.Errorf("%d images are named %q: refusing to pick one", len(have), s.Name)
	}
	if len(have) == 1 {
		got, _ := have[0].Properties[sha256Property].(string)
		if got != sum {
			return "", fmt.Errorf("image %q (id=%s) exists but records sha256 %q, not %s: delete it or choose another --name", s.Name, have[0].ID, got, sum)
		}
		if have[0].Status != images.ImageStatusActive {
			return "", fmt.Errorf("image %q (id=%s) is %s, not active: delete it and rerun", s.Name, have[0].ID, have[0].Status)
		}
		fmt.Fprintf(w, "image reused: %s id=%s\n", s.Name, have[0].ID)
		return have[0].ID, nil
	}
	// The digest is recorded only AFTER the bytes are verified: an image that
	// carries it is trusted by a rerun, so one that failed half way must not.
	props := map[string]string{}
	for k, v := range s.Props {
		props[k] = v
	}
	im, err := images.Create(ctx, c.image, images.CreateOpts{
		Name: s.Name, Visibility: &privateVisibility, DiskFormat: s.Format, ContainerFormat: "bare",
		MinDisk: s.MinDisk, MinRAM: s.MinRAM,
		Tags: []string{"osvm-image-build-windows"}, Properties: props,
	}).Extract()
	if err != nil {
		return "", fmt.Errorf("image create: %w", err)
	}
	fmt.Fprintf(w, "image created: %s id=%s\n", s.Name, im.ID)
	// drop removes the half-made image and says so, or says it could not.
	drop := func(cause error) (string, error) {
		if derr := images.Delete(context.WithoutCancel(ctx), c.image, im.ID).ExtractErr(); derr != nil {
			return "", fmt.Errorf("%w; image %s was NOT deleted (%v): delete it before rerunning", cause, im.ID, derr)
		}
		return "", fmt.Errorf("%w; image %s deleted", cause, im.ID)
	}
	afterHash(f)
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return drop(fmt.Errorf("%s: %w", s.Path, err))
	}
	start := time.Now()
	dr := &digestReader{r: f, h: sha256.New()}
	uerr := imagedata.Upload(ctx, c.image, im.ID, &progressReader{r: dr, total: size, w: w, start: start}).ExtractErr()
	if uerr != nil {
		return drop(fmt.Errorf("upload %s: %w", s.Name, uerr))
	}
	// The same inode can still be rewritten in place while it uploads: refuse
	// the image if what was sent is not what was hashed.
	if got := hex.EncodeToString(dr.h.Sum(nil)); got != sum {
		return drop(fmt.Errorf("%s changed while it was uploaded (hashed %s, sent %s)", s.Path, sum, got))
	}
	if err := waitImageActive(ctx, c, im.ID); err != nil {
		return drop(err)
	}
	patch := images.UpdateOpts{images.UpdateImageProperty{Op: images.AddOp, Name: sha256Property, Value: sum}}
	if _, err := images.Update(ctx, c.image, im.ID, patch).Extract(); err != nil {
		return drop(fmt.Errorf("record %s on %s: %w", sha256Property, s.Name, err))
	}
	fmt.Fprintf(w, "image active: %s id=%s (%s)\n", s.Name, im.ID, time.Since(start).Round(time.Second))
	return im.ID, nil
}

// progressReader prints one line per percent decile so a multi-GB upload shows life.
type progressReader struct {
	r     io.Reader
	total int64
	read  int64
	last  int64
	w     io.Writer
	start time.Time
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.read += int64(n)
	if p.total > 0 {
		if d := p.read * 10 / p.total; d > p.last {
			p.last = d
			fmt.Fprintf(p.w, "upload %d%% (%s)\n", d*10, time.Since(p.start).Round(time.Second))
		}
	}
	return n, err
}

var errNoISO = errors.New("--iso is required")
