package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

const secretMarker = "ZZ-secret-marker-ZZ"

// isolateHCL2 points the HCL2 search path at dirs (none by default) so that a
// test never reads the real ~/.config/openstack.
func isolateHCL2(t *testing.T, dirs []string) {
	t.Helper()
	old := hcl2SearchDirs
	hcl2SearchDirs = func() []string { return dirs }
	t.Cleanup(func() { hcl2SearchDirs = old })
}

func writeCfg(t *testing.T, dir, name, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

const goodClouds = `
cloud "alpha" {
  auth_type            = "password"
  region_name          = "RegionOne"
  interface            = "public"
  identity_api_version = 3
  verify               = false
  auth {
    auth_url         = "https://keystone.example/v3"
    username         = "u"
    project_name     = "p"
    user_domain_name = "Default"
    allow_reauth     = true
  }
}
cloud "beta" {
  region_name = "R2"
}
`

func TestParseHCL2Mapping(t *testing.T) {
	m, err := parseHCL2("c.hcl2", []byte(goodClouds))
	if err != nil {
		t.Fatal(err)
	}
	a := m["alpha"]
	if a.AuthType != "password" || a.RegionName != "RegionOne" || a.Interface != "public" ||
		a.IdentityAPIVersion != "3" || a.Verify == nil || *a.Verify {
		t.Fatalf("cloud attributes: %+v", a)
	}
	if a.AuthInfo == nil || a.AuthInfo.AuthURL != "https://keystone.example/v3" || a.AuthInfo.Username != "u" ||
		a.AuthInfo.ProjectName != "p" || a.AuthInfo.UserDomainName != "Default" || !a.AuthInfo.AllowReauth {
		t.Fatalf("auth: %+v", a.AuthInfo)
	}
	if b := m["beta"]; b.RegionName != "R2" || b.AuthInfo != nil || len(m) != 2 {
		t.Fatalf("beta: %+v", b)
	}
}

func TestParseHCL2Refusals(t *testing.T) {
	for name, tc := range map[string]struct{ src, want string }{
		"unknown attribute": {"cloud \"a\" {\n  regionname = \"x\"\n}\n", "c.hcl2:2:3: Unsupported argument"},
		"unknown auth attr": {"cloud \"a\" {\n  auth {\n    passwrd = \"x\"\n  }\n}\n", "c.hcl2:3:5: Unsupported argument"},
		"unknown block":     {"cloud \"a\" {\n  regions {\n  }\n}\n", "c.hcl2:2:3: Unsupported block type"},
		"top level attr":    {"x = 1\n", "c.hcl2:1:1: Unsupported argument"},
		"duplicate cloud":   {"cloud \"a\" {}\ncloud \"a\" {}\n", "c.hcl2:2:1: cloud \"a\" already defined at line 1"},
		"function":          {"cloud \"a\" {\n  region_name = file(\"/etc/passwd\")\n}\n", "c.hcl2:2:"},
		"variable":          {"cloud \"a\" {\n  region_name = env.HOME\n}\n", "c.hcl2:2:"},
		"template":          {"cloud \"a\" {\n  region_name = \"${env}\"\n}\n", "c.hcl2:2:"},
		"syntax":            {"cloud \"a\" {\n", "c.hcl2:"},
		"wrong type":        {"cloud \"a\" {\n  verify = \"maybe\"\n}\n", "c.hcl2:2:"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseHCL2("c.hcl2", []byte(tc.src))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestEscapedTemplateIsLiteral(t *testing.T) {
	m, err := parseHCL2("c.hcl2", []byte("cloud \"a\" {\n  region_name = \"a$${b}\"\n}\n"))
	if err != nil || m["a"].RegionName != "a${b}" {
		t.Fatalf("%v %+v", err, m["a"])
	}
}

// A secret in a malformed secrets file must not reach the error text, whatever
// HCL would quote or name in its diagnostics.
func TestSecretsNeverInErrors(t *testing.T) {
	for name, src := range map[string]string{
		"bare word":     "cloud \"a\" {\n  auth {\n    password = " + secretMarker + "\n  }\n}\n",
		"unclosed":      "cloud \"a\" {\n  auth {\n    password = \"" + secretMarker + "\"\n",
		"unknown attr":  "cloud \"a\" {\n  auth {\n    " + secretMarker + " = \"x\"\n  }\n}\n",
		"wrong type":    "cloud \"a\" {\n  auth {\n    allow_reauth = \"" + secretMarker + "\"\n  }\n}\n",
		"function":      "cloud \"a\" {\n  auth {\n    password = f(\"" + secretMarker + "\")\n  }\n}\n",
		"bad template":  "cloud \"a\" {\n  auth {\n    password = \"" + secretMarker + "${\"\n  }\n}\n",
		"stray quote":   "cloud \"a\" {\n  auth {\n    password = \"" + secretMarker + "\n  }\n}\n",
		"two passwords": "cloud \"a\" {\n  auth {\n    password = \"" + secretMarker + "\"\n    password = \"" + secretMarker + "\"\n  }\n}\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseHCL2("secrets.hcl2", []byte(src))
			if err == nil {
				t.Fatal("malformed secrets file accepted")
			}
			if strings.Contains(err.Error(), secretMarker) {
				t.Fatalf("secret leaked in error: %v", err)
			}
		})
	}
}

func TestSecretsFilePermissions(t *testing.T) {
	dir := t.TempDir()
	isolateHCL2(t, []string{dir})
	body := "cloud \"a\" {\n  auth {\n    password = \"" + secretMarker + "\"\n  }\n}\n"
	writeCfg(t, dir, hcl2SecretsName, body, 0o640)
	_, err := hcl2Opts{}.LoadSecureCloudsYAML()
	if err == nil || !strings.Contains(err.Error(), "too open") {
		t.Fatalf("group-readable secrets accepted: %v", err)
	}
	if strings.Contains(err.Error(), secretMarker) {
		t.Fatal("secret in permission error")
	}
	writeCfg(t, dir, hcl2SecretsName, body, 0o604)
	if _, err := (hcl2Opts{}).LoadSecureCloudsYAML(); err == nil {
		t.Fatal("world-readable secrets accepted")
	}
	writeCfg(t, dir, hcl2SecretsName, body, 0o600)
	m, err := hcl2Opts{}.LoadSecureCloudsYAML()
	if err != nil || m["a"].AuthInfo.Password != secretMarker {
		t.Fatalf("0600 secrets refused: %v", err)
	}
}

func TestFileSizeBound(t *testing.T) {
	dir := t.TempDir()
	isolateHCL2(t, []string{dir})
	big := "# " + strings.Repeat("x", maxHCL2Bytes) + "\n"
	writeCfg(t, dir, hcl2CloudsName, big, 0o600)
	if _, err := (hcl2Opts{}).LoadCloudsYAML(); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("oversized file accepted: %v", err)
	}
}

func TestNotRegularFileRefused(t *testing.T) {
	dir := t.TempDir()
	isolateHCL2(t, []string{dir})
	if err := os.Mkdir(filepath.Join(dir, hcl2CloudsName), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := (hcl2Opts{}).LoadCloudsYAML(); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("%v", err)
	}
}

func yamlFor(t *testing.T, name string) {
	t.Helper()
	p := writeCfg(t, t.TempDir(), "clouds.yaml", "clouds:\n  "+name+":\n    region_name: R\n", 0o600)
	t.Setenv("OS_CLIENT_CONFIG_FILE", p)
}

func TestDuplicateAcrossFormatsRefused(t *testing.T) {
	dir := t.TempDir()
	isolateHCL2(t, []string{dir})
	yamlFor(t, "alpha")
	hp := writeCfg(t, dir, hcl2CloudsName, goodClouds, 0o600)
	_, err := hcl2Opts{}.LoadCloudsYAML()
	if err == nil || !strings.Contains(err.Error(), `"alpha"`) || !strings.Contains(err.Error(), "clouds.yaml") ||
		!strings.Contains(err.Error(), hp) {
		t.Fatalf("duplicate not refused with names: %v", err)
	}
}

func TestMergeAcrossFormats(t *testing.T) {
	dir := t.TempDir()
	isolateHCL2(t, []string{dir})
	yamlFor(t, "gamma")
	writeCfg(t, dir, hcl2CloudsName, goodClouds, 0o600)
	m, err := hcl2Opts{}.LoadCloudsYAML()
	if err != nil || len(m) != 3 {
		t.Fatalf("%v %v", err, m)
	}
}

// secure.yaml is searched from the working directory first, so a test can
// place one there without touching the real ~/.config/openstack.
func TestDuplicateSecretsRefused(t *testing.T) {
	dir := t.TempDir()
	isolateHCL2(t, []string{dir})
	t.Chdir(dir)
	sec := "cloud \"zeta\" {\n  auth {\n    password = \"x\"\n  }\n}\n"
	hp := writeCfg(t, dir, hcl2SecretsName, sec, 0o600)
	writeCfg(t, dir, "secure.yaml", "clouds:\n  zeta:\n    auth:\n      password: y\n", 0o600)
	_, err := hcl2Opts{}.LoadSecureCloudsYAML()
	if err == nil || !strings.Contains(err.Error(), `"zeta"`) || !strings.Contains(err.Error(), "secure.yaml") ||
		!strings.Contains(err.Error(), hp) {
		t.Fatalf("duplicate secrets not refused: %v", err)
	}
	// Merged with a non-overlapping secure.yaml, both are returned.
	writeCfg(t, dir, "secure.yaml", "clouds:\n  other:\n    auth:\n      password: y\n", 0o600)
	m, err := hcl2Opts{}.LoadSecureCloudsYAML()
	if err != nil || len(m) != 2 || m["zeta"].AuthInfo.Password != "x" {
		t.Fatalf("%v %v", err, m)
	}
}

// End to end: a cloud defined only in clouds.hcl2 + secrets.hcl2 authenticates
// against the fake OpenStack, and `clouds` lists YAML and HCL2 names, names only.
func TestHCL2EndToEnd(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	isolateHCL2(t, []string{dir})
	yamlFor(t, "other")
	writeCfg(t, dir, hcl2CloudsName, `
cloud "test" {
  region_name          = "RegionOne"
  identity_api_version = 3
  auth {
    auth_url             = "`+f.srv.URL+`/v3"
    username             = "u"
    project_name         = "demo"
    user_domain_name     = "Default"
    project_domain_name  = "Default"
  }
}
`, 0o600)
	writeCfg(t, dir, hcl2SecretsName, "cloud \"test\" {\n  auth {\n    password = \"not-a-real-password\"\n  }\n}\n", 0o600)

	out, err := run(cloudArg, "inventory")
	if err != nil || !strings.Contains(out, "demo") {
		t.Fatalf("inventory via HCL2 failed: %v\n%s", err, out)
	}
	out, err = run("clouds")
	if err != nil || out != "other\ntest\n" {
		t.Fatalf("clouds: %v %q", err, out)
	}
	if strings.Contains(out, "not-a-real-password") {
		t.Fatal("secret listed")
	}
}

func TestHCL2EndToEndSecretsTooOpen(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	isolateHCL2(t, []string{dir})
	yamlFor(t, "other")
	writeCfg(t, dir, hcl2CloudsName, "cloud \"test\" {\n  auth {\n    auth_url = \""+f.srv.URL+"/v3\"\n  }\n}\n", 0o600)
	writeCfg(t, dir, hcl2SecretsName, "cloud \"test\" {\n  auth {\n    password = \""+secretMarker+"\"\n  }\n}\n", 0o644)
	out, err := run(cloudArg, "inventory")
	if err == nil || !strings.Contains(err.Error(), "too open") || strings.Contains(out+err.Error(), secretMarker) {
		t.Fatalf("%v %q", err, out)
	}
}

func FuzzParseHCL2(f *testing.F) {
	f.Add([]byte(goodClouds))
	f.Add([]byte("cloud \"a\" {\n  auth {\n    password = \"${x}\"\n  }\n}\n"))
	f.Add([]byte("cloud \"a\" {\n  region_name = file(\"/etc/passwd\")\n}\n"))
	f.Add([]byte("cloud \"a\" {\n  auth {\n    password = hunter2\n  }\n}\n"))
	f.Add([]byte("cloud \"a\" {\n  verify = \"x\"\n}\ncloud \"a\" {}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if !utf8.Valid(data) {
			return
		}
		// A known secret precedes the fuzzed text: no error may quote it.
		pre := "cloud \"s\" {\n  auth {\n    password = \"" + secretMarker + "\"\n  }\n}\n"
		_, err := parseHCL2("secrets.hcl2", []byte(pre+string(data)))
		if err != nil && strings.Contains(err.Error(), secretMarker) {
			t.Fatalf("secret in error: %v", err)
		}
	})
}
