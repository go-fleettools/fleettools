package main

import (
	"strings"
	"testing"
)

func TestWorldServiceOpensEachPortFromTheWorld(t *testing.T) {
	for _, c := range []struct {
		proto string
		port  string
	}{{"tcp", "443"}, {"udp", "51820"}} {
		f := worldFake(t)
		out, err := run(cloudArg, "allow", "--group=web", "--world-service", "--proto="+c.proto, "--port="+c.port)
		if err != nil {
			t.Fatal(err)
		}
		rs := ruleBodies(f)
		if len(rs) != 2 {
			t.Fatalf("%s/%s rules = %v", c.proto, c.port, rs)
		}
		for i, src := range []string{"0.0.0.0/0", "::/0"} {
			for _, want := range []string{`"remote_ip_prefix":"` + src + `"`, `"port_range_min":` + c.port, `"port_range_max":` + c.port, `"protocol":"` + c.proto + `"`, `"direction":"ingress"`} {
				if !strings.Contains(rs[i], want) {
					t.Errorf("rule %d lacks %s: %s", i, want, rs[i])
				}
			}
			if !strings.Contains(out, "rule added: "+c.proto+"/"+c.port+" from "+src+" in web id=r") {
				t.Errorf("no report for %s:\n%s", src, out)
			}
		}
	}
}

func TestWorldServiceOpensSeveralPorts(t *testing.T) {
	f := worldFake(t)
	if _, err := run(cloudArg, "allow", "--group=web", "--world-service", "--port=443", "--port=8443"); err != nil {
		t.Fatal(err)
	}
	if n := len(ruleBodies(f)); n != 4 {
		t.Fatalf("rules = %d, want 4", n)
	}
}

func TestWorldServiceIsIdempotent(t *testing.T) {
	f := worldFake(t)
	f.groups = `{"security_groups":[{"id":"g1","name":"web","security_group_rules":[` +
		`{"id":"w4","direction":"ingress","protocol":"udp","remote_ip_prefix":"0.0.0.0/0","port_range_min":51820,"port_range_max":51820},` +
		`{"id":"w6","direction":"ingress","protocol":"udp","remote_ip_prefix":"::/0","port_range_min":51820,"port_range_max":51820}]}]}`
	out, err := run(cloudArg, "allow", "--group=web", "--world-service", "--proto=udp", "--port=51820")
	if err != nil || len(ruleBodies(f)) != 0 || strings.Count(out, "rule exists: udp/51820") != 2 {
		t.Fatalf("%v %v\n%s", err, ruleBodies(f), out)
	}
}

func TestWorldServiceRefusals(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"--world-service", "--port=443"}, "--group is required"},
		{[]string{"--group=web", "--world-service", "--port=443", "--from=192.168.1.94/32"}, "exclusive with --from"},
		{[]string{"--group=web", "--world-service", "--port=443", "--from-json-url=https://x/y.json"}, "exclusive with --from-json-url"},
		{[]string{"--group=web", "--world-service", "--port=443", "--json-key=hooks"}, "exclusive with --from-json-url"},
		{[]string{"--group=web", "--world-service", "--port=443", "--from-group=s"}, "exclusive with --from-group"},
		{[]string{"--group=web", "--world-service", "--port=443", "--allow-shared"}, "exclusive with --allow-shared"},
		{[]string{"--group=web", "--world-service", "--port=443", "--create-group"}, "exclusive with --create-group"},
		{[]string{"--group=web", "--world-service", "--world-acme", "--port=80"}, "--world-acme and --world-service are exclusive"},
		{[]string{"--group=web", "--world-service"}, "--port is required"},
		{[]string{"--group=web", "--world-service", "--port=0"}, "out of range"},
		{[]string{"--group=web", "--world-service", "--port=65536"}, "out of range"},
		{[]string{"--group=web", "--world-service", "--port=-1"}, "out of range"},
		{[]string{"--group=web", "--world-service", "--port=22"}, "port 22"},
		{[]string{"--group=web", "--world-service", "--port=443", "--port=22"}, "port 22"},
		{[]string{"--group=web", "--world-service", "--port=443", "--proto=icmp"}, "tcp or udp"},
	}
	for _, c := range cases {
		t.Run(c.want+strings.Join(c.args, " "), func(t *testing.T) {
			f := worldFake(t)
			_, err := run(append([]string{cloudArg, "allow"}, c.args...)...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if len(f.created) != 0 {
				t.Errorf("wrote: %v", f.created)
			}
		})
	}
}

func TestWorldServiceRevokeRefusals(t *testing.T) {
	for _, args := range [][]string{
		{"--group=web", "--world-service", "--port=22"},
		{"--group=web", "--world-service", "--world-acme", "--port=80"},
		{"--group=web", "--world-service", "--port=443", "--from=192.168.1.94/32"},
	} {
		f := worldFake(t)
		if _, err := run(append([]string{cloudArg, "revoke"}, args...)...); err == nil {
			t.Errorf("%v: no refusal", args)
		}
		if len(f.created) != 0 {
			t.Errorf("%v: wrote %v", args, f.created)
		}
	}
}

func TestWorldServiceRefusesAGroupNotCarriedByExactlyOneServer(t *testing.T) {
	for name, servers := range map[string]string{
		"two":  `{"servers":[{"id":"s1","name":"a","security_groups":[{"name":"web"}]},{"id":"s2","name":"b","security_groups":[{"name":"web"}]}]}`,
		"none": `{"servers":[{"id":"s1","name":"a","security_groups":[{"name":"other"}]}]}`,
	} {
		f := worldFake(t)
		f.serversBody = servers
		_, err := run(cloudArg, "allow", "--group=web", "--world-service", "--port=443")
		if err == nil || !strings.Contains(err.Error(), "--world-service: security group") || !strings.Contains(err.Error(), "exactly one server") {
			t.Errorf("%s: %v", name, err)
		}
		if len(ruleBodies(f)) != 0 {
			t.Errorf("%s: wrote a rule", name)
		}
	}
}

func TestWorldServiceRevokeClosesOnlyTheNamedProtoAndPort(t *testing.T) {
	f := worldFake(t)
	f.groups = `{"security_groups":[{"id":"g1","name":"web","security_group_rules":[` +
		`{"id":"w4","direction":"ingress","protocol":"udp","remote_ip_prefix":"0.0.0.0/0","port_range_min":51820,"port_range_max":51820},` +
		`{"id":"w6","direction":"ingress","protocol":"udp","remote_ip_prefix":"::/0","port_range_min":51820,"port_range_max":51820},` +
		`{"id":"t4","direction":"ingress","protocol":"tcp","remote_ip_prefix":"0.0.0.0/0","port_range_min":51820,"port_range_max":51820},` +
		`{"id":"c4","direction":"ingress","protocol":"tcp","remote_ip_prefix":"0.0.0.0/0","port_range_min":443,"port_range_max":443},` +
		`{"id":"r22","direction":"ingress","protocol":"tcp","remote_ip_prefix":"0.0.0.0/0","port_range_min":22,"port_range_max":22}]}]}`
	out, err := run(cloudArg, "revoke", "--group=web", "--world-service", "--proto=udp", "--port=51820")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"rule deleted: udp/51820 from 0.0.0.0/0 in web id=w4", "rule deleted: udp/51820 from ::/0 in web id=w6"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if len(f.created) != 2 || strings.Contains(strings.Join(f.created, " "), "t4") || strings.Contains(strings.Join(f.created, " "), "c4") || strings.Contains(strings.Join(f.created, " "), "r22") {
		t.Errorf("deleted: %v", f.created)
	}
}
