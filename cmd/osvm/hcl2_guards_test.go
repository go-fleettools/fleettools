package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"testing"

	"github.com/gophercloud/utils/v2/openstack/clientconfig"
)

func TestUnreadableFileRefused(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode 000 file")
	}
	dir := t.TempDir()
	isolateHCL2(t, []string{dir})
	writeCfg(t, dir, hcl2CloudsName, goodClouds, 0o000)
	_, err := hcl2Opts{}.LoadCloudsYAML()
	if err == nil || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("unreadable file not reported: %v", err)
	}
}

func TestStatFailureRefused(t *testing.T) {
	dir := t.TempDir()
	p := writeCfg(t, dir, hcl2CloudsName, goodClouds, 0o600)
	boom := errors.New("stat boom")
	old := statHandle
	statHandle = func(*os.File) (os.FileInfo, error) { return nil, boom }
	t.Cleanup(func() { statHandle = old })
	if _, err := readHCL2(p, false); !errors.Is(err, boom) {
		t.Fatalf("stat error swallowed: %v", err)
	}
}

func TestReadFailureRefused(t *testing.T) {
	dir := t.TempDir()
	p := writeCfg(t, dir, hcl2CloudsName, goodClouds, 0o600)
	boom := errors.New("read boom")
	old := readAll
	readAll = func(io.Reader) ([]byte, error) { return nil, boom }
	t.Cleanup(func() { readAll = old })
	if _, err := readHCL2(p, false); !errors.Is(err, boom) {
		t.Fatalf("read error swallowed: %v", err)
	}
}

// stubYAML replaces the clouds.yaml loader (the real one also reads the
// user's home directory, which a test must not do).
func stubYAML(t *testing.T, err error) {
	t.Helper()
	old := loadYAMLClouds
	loadYAMLClouds = func() (map[string]clientconfig.Cloud, error) { return nil, err }
	t.Cleanup(func() { loadYAMLClouds = old })
}

// With no HCL2 file the loader is exactly clientconfig's: an absent or
// malformed clouds.yaml stays an error.
func TestNoHCL2FileKeepsYAMLBehaviour(t *testing.T) {
	isolateHCL2(t, nil)
	absent := fmt.Errorf("no clouds.yaml file found: %w", os.ErrNotExist)
	stubYAML(t, absent)
	if _, err := (hcl2Opts{}).LoadCloudsYAML(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("absent clouds.yaml and no HCL2 hidden: %v", err)
	}
	stubYAML(t, errors.New("bad yaml"))
	if _, err := (hcl2Opts{}).LoadCloudsYAML(); err == nil || err.Error() != "bad yaml" {
		t.Fatalf("malformed clouds.yaml hidden: %v", err)
	}
}

// With an HCL2 file: an absent clouds.yaml is fine, a malformed one is not.
func TestHCL2WithYAMLStates(t *testing.T) {
	dir := t.TempDir()
	isolateHCL2(t, []string{dir})
	writeCfg(t, dir, hcl2CloudsName, goodClouds, 0o600)
	stubYAML(t, fmt.Errorf("no clouds.yaml file found: %w", os.ErrNotExist))
	m, err := hcl2Opts{}.LoadCloudsYAML()
	if err != nil || len(m) != 2 {
		t.Fatalf("HCL2 alone refused: %v (%d clouds)", err, len(m))
	}
	stubYAML(t, errors.New("bad yaml"))
	if _, err := (hcl2Opts{}).LoadCloudsYAML(); err == nil || err.Error() != "bad yaml" {
		t.Fatalf("malformed clouds.yaml ignored: %v", err)
	}
}
