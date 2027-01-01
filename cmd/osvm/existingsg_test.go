package main

import (
	"strings"
	"testing"
)

func existingSGArgs(extra ...string) []string {
	return append([]string{cloudArg, "server", "create", "--name=vm", "--network=private-network",
		"--keypair=k", "--security-group=default"}, extra...)
}

func TestCreateWithExistingGroupCreatesNoGroup(t *testing.T) {
	f := newFake(t)
	f.groups = `{"security_groups":[{"id":"g1","name":"default","security_group_rules":[` +
		`{"direction":"ingress","remote_group_id":"g1"},{"direction":"egress"}]}]}`
	out, err := run(existingSGArgs()...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if req := serverRequest(t, f); !strings.Contains(req, `"security_groups":[{"name":"default"}]`) {
		t.Errorf("group not sent: %s", req)
	}
	for _, c := range f.created {
		if strings.Contains(c, "security-group") {
			t.Errorf("group or rule written: %s", c)
		}
	}
}

func TestCreateRefusesWorldOpenExistingGroup(t *testing.T) {
	f := newFake(t)
	f.groups = `{"security_groups":[{"id":"g1","name":"default","security_group_rules":[` +
		`{"direction":"ingress","remote_ip_prefix":"0.0.0.0/0"}]}]}`
	out, err := run(existingSGArgs()...)
	if err == nil || !strings.Contains(err.Error(), "world-open") {
		t.Fatalf("err=%v\n%s", err, out)
	}
	if len(f.created) != 0 {
		t.Errorf("wrote: %v", f.created)
	}
}

func TestCreateExistingGroupExcludesSSHFrom(t *testing.T) {
	for _, flag := range []string{"--ssh-from=192.168.1.94/32", "--sg-name=x"} {
		f := newFake(t)
		if out, err := run(existingSGArgs(flag)...); err == nil || len(f.created) != 0 {
			t.Errorf("%s accepted: %v %s", flag, err, out)
		}
	}
}

func TestCreateExistingGroupMissing(t *testing.T) {
	f := newFake(t)
	f.groups = `{"security_groups":[]}`
	if out, err := run(existingSGArgs()...); err == nil || len(f.created) != 0 {
		t.Errorf("accepted: %v %s", err, out)
	}
}
