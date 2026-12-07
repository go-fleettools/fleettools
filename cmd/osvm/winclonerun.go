package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumes"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/flavors"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/gophercloud/gophercloud/v2/openstack/image/v2/images"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/networks"
)

// cloneFollowEvery is the time between two reads of a clone's console; a
// variable so a test runs in milliseconds.
var cloneFollowEvery = 10 * time.Second

// cloneEnv is where a clone boots: the builder's flavor, network and group.
type cloneEnv struct {
	FlavorID, FlavorName, NetworkID, NetworkName, Group string
}

// resolveCloneEnv resolves the builder's network, security group and flavor to
// exactly one each; imageBuildWindows boots the builder with them and the
// clone gate boots its clone with the same.
func resolveCloneEnv(ctx context.Context, c *clients, network, group, flavor string) (cloneEnv, error) {
	ns, err := collect(ctx, networks.List(c.network, networks.ListOpts{Name: network}), networks.ExtractNetworks)
	if err != nil || len(ns) != 1 {
		return cloneEnv{}, fmt.Errorf("network %q: want exactly one, got %d (%v)", network, len(ns), err)
	}
	sg, err := oneGroup(ctx, c, group)
	if err != nil {
		return cloneEnv{}, err
	}
	fl, err := collect(ctx, flavors.ListDetail(c.compute, nil), flavors.ExtractFlavors)
	if err != nil {
		return cloneEnv{}, err
	}
	f, err := pickFlavor(fl, flavor, builderRAMMB, 0)
	if err != nil {
		return cloneEnv{}, err
	}
	return cloneEnv{FlavorID: f.ID, FlavorName: f.Name, NetworkID: ns[0].ID, NetworkName: ns[0].Name, Group: sg.Name}, nil
}

// markerSeq matches console lines against an ordered list of "OSVM: <mark>"
// markers: a marker counts only after the ones before it.
type markerSeq struct {
	want []string
	next int
}

// feed consumes one console line and reports whether every marker has been seen.
func (m *markerSeq) feed(line string) bool {
	if m.next < len(m.want) && strings.Contains(line, "OSVM: "+m.want[m.next]) {
		m.next++
	}
	return m.next == len(m.want)
}

// missing is the first marker not yet seen ("" when all were).
func (m *markerSeq) missing() string {
	if m.next < len(m.want) {
		return m.want[m.next]
	}
	return ""
}

// cloneUserData is the userdata of the gate's clone: cloudbase-init runs a
// script that starts with the #ps1_sysnative header line (its userdata plugin
// matches ^#(ps1|ps1_sysnative)\s), and this one only prints the last marker.
func cloneUserData() []byte {
	return []byte("#ps1_sysnative\ncmd.exe /c '>\\\\.\\COM1 echo OSVM: " + cloneMarkRunnerReady + "'\n")
}

// runClone boots one clone of an image from a fresh volume with the given
// userdata, follows its console through onLine until that returns true, and
// ALWAYS deletes the server and its volume afterwards. mark is told the host's
// milestones ("volume available", "server created", "status X").
func runClone(ctx context.Context, c *clients, env cloneEnv, image, name string, userData []byte, w io.Writer,
	mark func(string), onLine func(string) (bool, error)) (err error) {
	if c.volume == nil {
		return errors.New("the project has no block storage service: a clone boots from a volume")
	}
	vol, verr := volumeFromImage(ctx, c, name, image, builderDiskGB, w)
	srvID := ""
	defer func() {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		if srvID != "" {
			if derr := servers.Delete(dctx, c.compute, srvID).ExtractErr(); derr != nil {
				fmt.Fprintf(w, "WARNING: clone %s was NOT deleted: %v\n", srvID, derr)
			} else {
				fmt.Fprintln(w, "clone deleted:", srvID)
			}
		}
		// the server deletes the volume with it (DeleteOnTermination); delete it
		// here only when no server took it over
		if vol != "" && srvID == "" {
			if derr := volumes.Delete(dctx, c.volume, vol, volumes.DeleteOpts{}).ExtractErr(); derr != nil {
				fmt.Fprintf(w, "WARNING: volume %s was NOT deleted: %v\n", vol, derr)
			}
		}
	}()
	if verr != nil {
		return verr
	}
	mark("volume available")
	srv, cerr := servers.Create(ctx, c.compute, servers.CreateOpts{
		Name: name, FlavorRef: env.FlavorID,
		Networks:       []servers.Network{{UUID: env.NetworkID}},
		SecurityGroups: []string{env.Group},
		UserData:       userData,
		BlockDevice: []servers.BlockDevice{
			{SourceType: servers.SourceVolume, UUID: vol, DestinationType: servers.DestinationVolume, BootIndex: 0, DiskBus: "sata", DeleteOnTermination: true},
		},
	}, nil).Extract()
	if cerr != nil {
		return fmt.Errorf("clone: %w", cerr)
	}
	srvID = srv.ID
	mark("server created")
	fmt.Fprintln(w, "clone created:", srvID)
	return followConsole(ctx, c, srvID, cloneFollowEvery,
		func(st string) { mark("status " + st) },
		onLine)
}

// cloneGate boots a clone of the candidate image and requires the four markers
// of a healthy first boot, in order, within timeout. A pass proves the image
// specializes, completes OOBE and runs its userdata: an image whose answer
// file was ignored, or whose OOBE hangs, never gets its name.
func cloneGate(ctx context.Context, c *clients, env cloneEnv, image, name string, timeout time.Duration, w io.Writer) error {
	gctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	seq := &markerSeq{want: cloneGateMarkers}
	start := volNow()
	err := runClone(gctx, c, env, image, name+"-gate", cloneUserData(), w,
		func(m string) { fmt.Fprintf(w, "clone %s: %s\n", stamp(volNow().Sub(start)), m) },
		func(l string) (bool, error) {
			before := seq.next
			done := seq.feed(l)
			if seq.next != before {
				fmt.Fprintf(w, "clone %s: %s\n", stamp(volNow().Sub(start)), seq.want[before])
			}
			return done, nil
		})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errServerShutoff):
		return fmt.Errorf("clone gate: the clone powered off before it printed %q", "OSVM: "+seq.missing())
	case errors.Is(err, context.DeadlineExceeded) && gctx.Err() != nil:
		return fmt.Errorf("clone gate: no %q on the clone's console after %s", "OSVM: "+seq.missing(), timeout)
	}
	return fmt.Errorf("clone gate: %w", err)
}

// renameImage gives an image its final name.
func renameImage(ctx context.Context, c *clients, id, name string) error {
	_, err := images.Update(ctx, c.image, id, images.UpdateOpts{images.ReplaceImageName{NewName: name}}).Extract()
	return err
}
