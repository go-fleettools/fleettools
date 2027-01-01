package main

import (
	"context"
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func optArgs(extra ...string) []string {
	return append([]string{cloudArg, "server", "create", "--name=vm", "--network=private-network",
		"--keypair=k", "--ssh-from=192.168.1.94/32"}, extra...)
}

func serverRequest(t *testing.T, f *fakeCloud) string {
	t.Helper()
	for _, c := range f.created {
		if strings.HasPrefix(c, "POST /compute/v2.1/servers ") {
			return c
		}
	}
	t.Fatalf("no server request: %v", f.created)
	return ""
}

// onlyNetwork answers a network listing filtered on another name with nothing,
// as Neutron does; the default fake ignores the filter.
func onlyNetwork(name string) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		q := r.URL.Query().Get("name")
		if r.URL.Path != "/network/v2.0/networks" || q == "" || q == name {
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"networks":[]}`))
		return true
	}
}

func TestCreateDefaultRequestIsUnchanged(t *testing.T) {
	f := newFake(t)
	if out, err := run(optArgs()...); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	req := serverRequest(t, f)
	if want := base64.StdEncoding.EncodeToString([]byte(userData)); !strings.Contains(req, want) {
		t.Errorf("default user_data missing: %s", req)
	}
	if strings.Contains(req, "config_drive") || strings.Count(req, `"uuid"`) != 1 {
		t.Errorf("unasked options sent: %s", req)
	}
}

func TestCreateUserDataConfigDriveAndExtraNIC(t *testing.T) {
	f := newFake(t)
	file := filepath.Join(t.TempDir(), "ud")
	const body = "#cloud-config\nhostname: x\n"
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := run(optArgs("--user-data-file="+file, "--config-drive", "--extra-network=private-network")...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	req := serverRequest(t, f)
	for _, want := range []string{base64.StdEncoding.EncodeToString([]byte(body)), `"config_drive":true`} {
		if !strings.Contains(req, want) {
			t.Errorf("request lacks %q: %s", want, req)
		}
	}
	if strings.Count(req, `"uuid":"n1"`) != 2 {
		t.Errorf("want two NICs: %s", req)
	}
	for _, want := range []string{"plan: extra-networks=private-network", "plan: user-data=" + file, "bytes=26", "plan: config-drive=true"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "hostname: x") {
		t.Errorf("user_data content printed:\n%s", out)
	}
}

func TestCreateCloudOptionRefusalsWriteNothing(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	big := filepath.Join(dir, "big")
	for p, n := range map[string]int{empty: 0, big: maxUserData + 1} {
		if err := os.WriteFile(p, make([]byte, n), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	unreadable := filepath.Join(dir, "unreadable")
	if err := os.WriteFile(unreadable, []byte("x"), 0o000); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"--user-data-file=" + empty:      "regular file",
		"--user-data-file=" + big:        "regular file",
		"--user-data-file=" + dir:        "regular file",
		"--user-data-file=/no/such/file": "--user-data-file",
		"--extra-network=nope":           `network "nope"`,
	}
	if os.Getuid() > 0 {
		cases["--user-data-file="+unreadable] = "--user-data-file"
	}
	for arg, want := range cases {
		f := newFake(t)
		f.override = onlyNetwork("private-network")
		_, err := run(optArgs(arg)...)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", arg, err)
		}
		if len(f.created) != 0 {
			t.Errorf("%s wrote: %v", arg, f.created)
		}
	}
}

func TestImageUploadProperties(t *testing.T) {
	f := newFake(t)
	file := filepath.Join(t.TempDir(), "disk.qcow2")
	if err := os.WriteFile(file, []byte(imgBody), 0o600); err != nil {
		t.Fatal(err)
	}
	pe := pollEvery
	pollEvery = 0
	t.Cleanup(func() { pollEvery = pe })
	out, err := run(cloudArg, "image", "upload", "--file="+file, "--name=mine",
		"--property=hw_disk_bus=scsi", "--property=hw_scsi_model=virtio-scsi")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	all := strings.Join(f.created, "\n")
	for _, want := range []string{`"hw_disk_bus":"scsi"`, `"hw_scsi_model":"virtio-scsi"`, `"visibility":"private"`} {
		if !strings.Contains(all, want) {
			t.Errorf("requests lack %q:\n%s", want, all)
		}
	}
}

// A caller that skips validate must still be refused, before the file is read.
func TestImageUploadRefusesABadPropertyBeforeReadingTheFile(t *testing.T) {
	var out strings.Builder
	o := imageOpts{File: "/no/file", Name: "mine", Properties: []string{"visibility=public"}}
	err := imageUpload(context.Background(), "nocloud", o, &out)
	if err == nil || !strings.Contains(err.Error(), "--property") {
		t.Errorf("err = %v", err)
	}
	if out.Len() != 0 {
		t.Errorf("printed: %s", out.String())
	}
}

func TestImageOptsValidateRefusesABadProperty(t *testing.T) {
	o := imageOpts{File: "disk", Name: "mine", DiskFormat: "qcow2", Properties: []string{"visibility=public"}}
	if err := o.validate(); err == nil || !strings.Contains(err.Error(), "--property") {
		t.Errorf("err = %v", err)
	}
}

func TestImageUploadPropertyRefusals(t *testing.T) {
	for _, args := range [][]string{
		{"--property=visibility=public"},
		{"--property=owner=x"},
		{"--property=hw_disk_bus"},
		{"--property=hw_disk_bus="},
		{"--property=hw_=x"},
		{"--property=hw_a=1", "--property=hw_a=2"},
	} {
		f := newFake(t)
		_, err := run(append([]string{cloudArg, "image", "upload", "--file=/no/file", "--name=mine"}, args...)...)
		if err == nil || !strings.Contains(err.Error(), "--property") {
			t.Errorf("%v: %v", args, err)
		}
		if f.callCount("POST /v3/auth/tokens") != 0 {
			t.Errorf("%v reached the cloud", args)
		}
	}
}
