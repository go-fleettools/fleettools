package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// builderConfig is the part of the builder's cloud-config these tests read.
type builderConfig struct {
	Packages []string `yaml:"packages"`
	Users    []string `yaml:"users"`
	System   struct {
		DefaultUser struct {
			Name   string   `yaml:"name"`
			Home   string   `yaml:"home"`
			Shell  string   `yaml:"shell"`
			Groups []string `yaml:"groups"`
			Sudo   string   `yaml:"sudo"`
		} `yaml:"default_user"`
	} `yaml:"system_info"`
	RunCmd [][]string `yaml:"runcmd"`
}

func parseBuilder(t *testing.T) builderConfig {
	t.Helper()
	var c builderConfig
	if err := yaml.Unmarshal([]byte(buildUserData(defaultPackages)), &c); err != nil {
		t.Fatalf("the builder's cloud-config is not YAML: %v", err)
	}
	return c
}

// The account must be the one GARM declares at boot: cloud-init skips an account
// that already exists, groups included.
func TestLinuxImageCreatesTheAccountGARMUses(t *testing.T) {
	c := parseBuilder(t)
	u := c.System.DefaultUser
	if !slices.Equal(c.Users, []string{"default"}) || u.Name != "runner" || u.Home != "/home/runner" ||
		u.Shell != "/bin/bash" || u.Sudo != "ALL=(ALL) NOPASSWD:ALL" {
		t.Errorf("users = %v, default user = %+v", c.Users, u)
	}
	want := []string{"sudo", "adm", "cdrom", "dialout", "dip", "video", "plugdev", "netdev", "docker", "lxd"}
	if !slices.Equal(u.Groups, want) {
		t.Errorf("groups = %v, want %v", u.Groups, want)
	}
	if !slices.Equal(c.Packages, defaultPackages) {
		t.Errorf("packages = %v", c.Packages)
	}
}

// Every step runs in one sh -ec, in this order, and the marker comes last: a
// failed step then leaves no marker, and no image is taken.
func TestLinuxImageInstallsAPinnedRunnerBeforeTheMarker(t *testing.T) {
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(linuxRunnerSHA256) {
		t.Errorf("not a SHA-256: %q", linuxRunnerSHA256)
	}
	c := parseBuilder(t)
	if len(c.RunCmd) != 1 || len(c.RunCmd[0]) != 3 || c.RunCmd[0][0] != "sh" || c.RunCmd[0][1] != "-ec" {
		t.Fatalf("runcmd = %q, want one sh -ec", c.RunCmd)
	}
	rest := c.RunCmd[0][2]
	for _, step := range []string{
		"test -f /etc/udev/rules.d/99-kvm-open.rules; ",
		"test ! -e /home/runner/actions-runner; ",
		"--fail -sSL -o /root/actions-runner.tar.gz https://github.com/actions/runner/releases/download/v" +
			linuxRunnerVersion + "/actions-runner-linux-x64-" + linuxRunnerVersion + ".tar.gz; ",
		"echo '" + linuxRunnerSHA256 + "  /root/actions-runner.tar.gz' | sha256sum -c -; ",
		"mkdir /home/runner/actions-runner; ",
		"tar xzf /root/actions-runner.tar.gz -C /home/runner/actions-runner; ",
		"rm /root/actions-runner.tar.gz; ",
		"chown -R runner:runner /home/runner/actions-runner; ",
		"(cd /home/runner/actions-runner && ./bin/installdependencies.sh); ",
		"test x$(su -l -c '/home/runner/actions-runner/bin/Runner.Listener --version' runner) = x" + linuxRunnerVersion + "; ",
		"rm -rf /home/runner/actions-runner/_diag; ",
		"apt-get clean; ",
		"echo " + buildMarker + " >/dev/console",
	} {
		_, after, ok := strings.Cut(rest, step)
		if !ok {
			t.Fatalf("step missing or out of order: %q\nin: %s", step, c.RunCmd[0][2])
		}
		rest = after
	}
	if rest != "" {
		t.Errorf("steps after the marker: %q", rest)
	}
}
