package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/flavors"
	"github.com/gophercloud/gophercloud/v2/pagination"
)

const (
	flavorPath = "/compute/v2.1/flavors/f8"
	specsPath  = flavorPath + "/os-extra_specs"
	flavorBody = `{"flavor":{"id":"f8","name":"vd.8","ram":16000,"vcpus":8,"disk":40}}`
	specsBody  = `{"extra_specs":{"hw:cpu_sockets":"1","aggregate:kind":"a\nextra_spec b"}}`
)

// withFlavor serves one flavor, f8, and its extra specs; any other is a 404.
func withFlavor(t *testing.T, flavor, specs string) *fakeCloud {
	t.Helper()
	f := newFake(t)
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasPrefix(r.URL.Path, "/compute/v2.1/flavors/") || r.URL.Path == "/compute/v2.1/flavors/detail" {
			return false
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		code, failing := f.fail[r.Method+" "+r.URL.Path]
		switch {
		case failing:
			w.WriteHeader(code)
		case r.Method != http.MethodGet:
			w.WriteHeader(http.StatusMethodNotAllowed)
		case r.URL.Path == flavorPath:
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, flavor)
		case r.URL.Path == specsPath:
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, specs)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
		return true
	}
	return f
}

func TestFlavorShow(t *testing.T) {
	withFlavor(t, flavorBody, specsBody)
	out, err := run(cloudArg, "flavor", "show", "f8")
	want := "flavor=f8 vcpus=8 ram=16000MiB disk=40GiB name=\"vd.8\"\n" +
		"extra_spec \"aggregate:kind\"=\"a\\nextra_spec b\"\n" +
		"extra_spec \"hw:cpu_sockets\"=\"1\"\n" +
		"2 extra specs\n"
	if err != nil || out != want {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestFlavorShowJSON(t *testing.T) {
	withFlavor(t, flavorBody, specsBody)
	out, err := run(cloudArg, "flavor", "show", "f8", "--json")
	var got struct {
		ID         string            `json:"id"`
		VCPUs      int               `json:"vcpus"`
		ExtraSpecs map[string]string `json:"extra_specs"`
	}
	if err != nil || json.Unmarshal([]byte(out), &got) != nil || got.ID != "f8" || got.VCPUs != 8 || got.ExtraSpecs["hw:cpu_sockets"] != "1" || len(got.ExtraSpecs) != 2 {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestFlavorShowWithoutExtraSpecs(t *testing.T) {
	withFlavor(t, flavorBody, `{"extra_specs":{}}`)
	out, err := run(cloudArg, "flavor", "show", "f8")
	if err != nil || !strings.HasSuffix(out, "\n0 extra specs\n") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// Nothing that could not be read may look like a flavor without extra specs.
func TestFlavorShowRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, flavor, specs, fail, want string
		status, code                    int
		args                            []string
	}{
		{name: "no cloud", want: "--cloud is required", code: 1, args: []string{"flavor", "show", "f8"}},
		{name: "not an id", want: "is not an id", code: 1, args: []string{cloudArg, "flavor", "show", "f8/os-extra_specs"}},
		{name: "absent", want: "flavor f9 not found", code: exitNotFound, args: []string{cloudArg, "flavor", "show", "f9"}},
		{name: "empty object", flavor: `{}`, want: "holds no flavor", code: exitUnread},
		{name: "null", flavor: `null`, want: "holds no flavor", code: exitUnread},
		{name: "no id", flavor: `{"flavor":{"vcpus":8,"ram":1}}`, want: "without an id", code: exitUnread},
		{name: "no vcpus", flavor: `{"flavor":{"id":"f8","ram":1}}`, want: "without vcpus or ram", code: exitUnread},
		{name: "no ram", flavor: `{"flavor":{"id":"f8","vcpus":1}}`, want: "without vcpus or ram", code: exitUnread},
		{name: "other id", flavor: `{"flavor":{"id":"f9","vcpus":1,"ram":1}}`, want: `the answer is for flavor "f9"`, code: exitUnread},
		{name: "flavor refused", fail: flavorPath, status: 403, want: "flavor f8 could not be read", code: exitUnread},
		{name: "specs refused", fail: specsPath, status: 403, want: "extra specs of flavor f8 could not be read", code: exitUnread},
		{name: "specs absent", fail: specsPath, status: 404, want: "extra specs of flavor f8 could not be read", code: exitUnread},
		{name: "specs without key", specs: `{}`, want: "holds no extra specs", code: exitUnread},
		{name: "specs null", specs: `{"extra_specs":null}`, want: "holds no extra specs", code: exitUnread},
		{name: "specs not text", specs: `{"extra_specs":{"a":[1]}}`, want: "extra specs of flavor f8 could not be read", code: exitUnread},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.flavor == "" {
				tc.flavor = flavorBody
			}
			if tc.specs == "" {
				tc.specs = specsBody
			}
			if tc.args == nil {
				tc.args = []string{cloudArg, "flavor", "show", "f8"}
			}
			f := withFlavor(t, tc.flavor, tc.specs)
			if tc.fail != "" {
				f.fail["GET "+tc.fail] = tc.status
			}
			out, err := run(tc.args...)
			if err == nil || !strings.Contains(err.Error(), tc.want) || exitCodeOf(err) != tc.code || strings.Contains(out, "flavor=") {
				t.Fatalf("err %v, exit %d\n%s", err, exitCodeOf(err), out)
			}
		})
	}
}

func TestFlavorList(t *testing.T) {
	f := newFake(t)
	out, err := run(cloudArg, "flavor", "list")
	want := "flavor=f1 vcpus=1 ram=2048MiB disk=10GiB name=\"vd.1\"\n" +
		"flavor=f2 vcpus=6 ram=12268MiB disk=20GiB name=\"os.6\"\n2 flavors\n"
	if err != nil || out != want {
		t.Fatalf("%v\n%s", err, out)
	}
	f.flavors = `{"flavors":[]}`
	if out, err = run(cloudArg, "flavor", "list"); err != nil || out != "0 flavors\n" {
		t.Fatalf("empty: %v\n%s", err, out)
	}
	out, err = run(cloudArg, "flavor", "list", "--json")
	var got struct {
		Count   *int        `json:"count"`
		Flavors []flavorRow `json:"flavors"`
	}
	if err != nil || json.Unmarshal([]byte(out), &got) != nil || got.Count == nil || *got.Count != 0 || got.Flavors == nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
}

func TestFlavorListUnread(t *testing.T) {
	if _, err := run("flavor", "list"); err == nil || !strings.Contains(err.Error(), "--cloud is required") {
		t.Fatalf("no cloud: %v", err)
	}
	one := `{"id":"f1","name":"a","ram":1,"vcpus":1}`
	for name, body := range map[string]string{
		"listed twice":          `{"flavors":[` + one + `,` + one + `]}`,
		"without an id":         `{"flavors":[{"name":"a","ram":1,"vcpus":1}]}`,
		"without vcpus or ram":  `{"flavors":[{"id":"f1","name":"a"}]}`,
		"could not be listed c": `{"flavors":[{"id":7}]}`,
	} {
		f := newFake(t)
		f.flavors = body
		out, err := run(cloudArg, "flavor", "list")
		if err == nil || exitCodeOf(err) != exitUnread || !strings.Contains(err.Error(), name) || strings.Contains(out, "flavor=") {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
	}
}

func TestFlavorListDecodeFailure(t *testing.T) {
	newFake(t)
	old := extractFlavors
	t.Cleanup(func() { extractFlavors = old })
	extractFlavors = func(pagination.Page) ([]flavors.Flavor, error) { return nil, errors.New("bad page") }
	if _, err := run(cloudArg, "flavor", "list"); err == nil || exitCodeOf(err) != exitUnread || !strings.Contains(err.Error(), "bad page") {
		t.Fatalf("%v", err)
	}
}

func TestFlavorConnectFailure(t *testing.T) {
	for _, args := range [][]string{{"list"}, {"show", "f8"}} {
		f := newFake(t)
		f.fail["POST /v3/auth/tokens"] = 0
		if _, err := run(append([]string{cloudArg, "flavor"}, args...)...); err == nil || exitCodeOf(err) != exitUnread {
			t.Fatalf("%v: %v", args, err)
		}
	}
}
