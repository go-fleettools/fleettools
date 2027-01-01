package main

import (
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
// failed step then leaves no marker, and no image is taken. The whole command is
// compared, version and digest included, so that a step added, dropped or
// neutralised ("set +e", "true ||") is seen, and so is a version moved without
// its digest.
func TestLinuxImageInstallsAPinnedRunnerBeforeTheMarker(t *testing.T) {
	want := []string{
		"dpkg -s qemu-system-x86 >/dev/null",
		"dpkg -s qemu-utils >/dev/null",
		"dpkg -s xz-utils >/dev/null",
		"dpkg -s tesseract-ocr >/dev/null",
		"dpkg -s imagemagick >/dev/null",
		"dpkg -s curl >/dev/null",
		"dpkg -s ca-certificates >/dev/null",
		"dpkg -s git >/dev/null",
		"dpkg -s jq >/dev/null",
		"dpkg -s sudo >/dev/null",
		"dpkg -s tar >/dev/null",
		"dpkg -s unzip >/dev/null",
		"test -f /etc/udev/rules.d/99-kvm-open.rules",
		"test ! -e /home/runner/actions-runner",
		"curl --proto =https --proto-redir =https --retry 5 --retry-delay 5 --retry-connrefused --fail -sSL -o /root/actions-runner.tar.gz" +
			" https://github.com/actions/runner/releases/download/v2.339.1/actions-runner-linux-x64-2.339.1.tar.gz",
		"echo '54f810059f43463d2caf9d57fec2fc04fab8f57fd207c6d77be57ff7f07ba11f  /root/actions-runner.tar.gz' | sha256sum -c -",
		"mkdir /home/runner/actions-runner",
		"tar xzf /root/actions-runner.tar.gz -C /home/runner/actions-runner",
		"rm /root/actions-runner.tar.gz",
		"chown -R runner:runner /home/runner/actions-runner",
		"(cd /home/runner/actions-runner && ./bin/installdependencies.sh)",
		"v=$(su -l -c '/home/runner/actions-runner/bin/Runner.Listener --version' runner)",
		"test x$v = x2.339.1",
		"rm -rf /home/runner/actions-runner/_diag",
		"apt-get clean",
		"echo " + buildMarker + " >/dev/console",
	}
	c := parseBuilder(t)
	if len(c.RunCmd) != 1 || len(c.RunCmd[0]) != 3 || c.RunCmd[0][0] != "sh" || c.RunCmd[0][1] != "-ec" {
		t.Fatalf("runcmd = %q, want one sh -ec", c.RunCmd)
	}
	if got := strings.Split(c.RunCmd[0][2], "; "); !slices.Equal(got, want) {
		t.Errorf("steps:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
