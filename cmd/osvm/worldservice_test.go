package main

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"testing"

	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/security/rules"
)

func TestWorldServiceOpensEachPortFromTheWorld(t *testing.T) {
	for _, c := range []struct {
		proto string
		port  string
	}{{"tcp", "443"}, {"udp", "51820"}} {
		f := worldFake(t)
		out, err := run(cloudArg, "secgroup", "allow", "--group=web", "--world-service", "--proto="+c.proto, "--port="+c.port)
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
	if _, err := run(cloudArg, "secgroup", "allow", "--group=web", "--world-service", "--proto=udp", "--port=443", "--port=1194"); err != nil {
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
	out, err := run(cloudArg, "secgroup", "allow", "--group=web", "--world-service", "--proto=udp", "--port=51820")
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
		{[]string{"--group=web", "--world-service", "--proto=tcp", "--port=22"}, "tcp/22 is not opened to the world"},
		{[]string{"--group=web", "--world-service", "--proto=tcp", "--port=443", "--port=22"}, "tcp/22 is not opened to the world"},
		{[]string{"--group=web", "--world-service", "--port=443", "--proto=icmp"}, "tcp or udp"},
		{[]string{"--group=web", "--world-service", "--port=443"}, "--proto is required"},
		{[]string{"--group=web", "--world-service", "--proto=tcp", "--port=443", "--port=3389"}, "the allowed set is tcp/443, udp/443, udp/51820, tcp/1194, udp/1194, udp/500, udp/4500"},
	}
	for _, c := range cases {
		t.Run(c.want+strings.Join(c.args, " "), func(t *testing.T) {
			f := worldFake(t)
			_, err := run(append([]string{cloudArg, "secgroup", "allow"}, c.args...)...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if len(f.created) != 0 {
				t.Errorf("wrote: %v", f.created)
			}
		})
	}
}

// The allowed set is the whole contract: exactly these seven pairs open.
func TestWorldServiceOpensOnlyTheAllowedSet(t *testing.T) {
	allowed := map[string]bool{"tcp/443": true, "udp/443": true, "udp/51820": true, "tcp/1194": true, "udp/1194": true, "udp/500": true, "udp/4500": true}
	if len(worldServiceAllowed) != len(allowed) {
		t.Fatalf("worldServiceAllowed has %d entries, want %d", len(worldServiceAllowed), len(allowed))
	}
	for pair := range allowed {
		proto, port, _ := strings.Cut(pair, "/")
		f := worldFake(t)
		if _, err := run(cloudArg, "secgroup", "allow", "--group=web", "--world-service", "--proto="+proto, "--port="+port); err != nil {
			t.Errorf("%s: %v", pair, err)
		}
		if n := len(ruleBodies(f)); n != 2 {
			t.Errorf("%s: %d rules, want 2", pair, n)
		}
	}
	if got, want := worldServiceAllowedList(), "tcp/443, udp/443, udp/51820, tcp/1194, udp/1194, udp/500, udp/4500"; got != want {
		t.Errorf("list = %q, want %q", got, want)
	}
}

// Anything outside the allowed set is refused, in both protocols: the
// administration, database and discovery ports of the first review, and the
// ones a deny list missed (memcached, etcd, kubelet, snmp, rpcbind, mssql).
func TestWorldServiceRefusesEverythingOutsideTheAllowedSet(t *testing.T) {
	ports := []int{22, 23, 25, 53, 80, 111, 161, 445, 1433, 2375, 2376, 2379, 3306, 3389, 5432, 5900, 6379, 6443, 8443, 9200, 10250, 11211, 27017}
	for _, port := range ports {
		for _, proto := range []string{"tcp", "udp"} {
			if worldServiceAllows(proto, port) {
				continue // tcp/443 style pairs are covered by the allowed-set test
			}
			f := worldFake(t)
			_, err := run(cloudArg, "secgroup", "allow", "--group=web", "--world-service", "--proto="+proto, "--port="+strconv.Itoa(port))
			msg := fmt.Sprintf("%s/%d is not opened to the world; the allowed set is tcp/443", proto, port)
			if err == nil || !strings.Contains(err.Error(), msg) {
				t.Errorf("%s/%d: err = %v, want %q", proto, port, err, msg)
			}
			if len(f.created) != 0 {
				t.Errorf("%s/%d: wrote %v", proto, port, f.created)
			}
		}
	}
}

// Regression for the second review: the deny list let these through.
func TestWorldServiceDenyListGapsOfTheSecondReviewAreRefused(t *testing.T) {
	for _, c := range [][2]string{{"udp", "11211"}, {"tcp", "2379"}, {"tcp", "10250"}, {"udp", "161"}, {"tcp", "111"}, {"tcp", "1433"}} {
		f := worldFake(t)
		_, err := run(cloudArg, "secgroup", "allow", "--group=web", "--world-service", "--proto="+c[0], "--port="+c[1])
		if err == nil {
			t.Errorf("%s/%s opened to the world: %d rules", c[0], c[1], len(ruleBodies(f)))
		}
	}
}

func TestTooWide(t *testing.T) {
	for p, want := range map[string]bool{
		"0.0.0.0/0": true, "0.0.0.0/1": true, "128.0.0.0/1": true, "0.0.0.0/7": true,
		"10.0.0.0/8": false, "192.168.1.0/24": false, "1.2.3.4/32": false,
		"::/0": true, "0::/0": true, "::/15": true, "2000::/16": false, "2a0a:a440::/29": false,
		"::ffff:0.0.0.0/96": true, "::ffff:10.0.0.0/104": false, "::ffff:0.0.0.0/103": true,
	} {
		if got := tooWide(netip.MustParsePrefix(p)); got != want {
			t.Errorf("tooWide(%s) = %v, want %v", p, got, want)
		}
	}
}

func TestWorldRule(t *testing.T) {
	for name, c := range map[string]struct {
		r    rules.SecGroupRule
		want bool
	}{
		"null prefix no group":           {rules.SecGroupRule{Direction: "ingress"}, true},
		"null prefix with group":         {rules.SecGroupRule{Direction: "ingress", RemoteGroupID: "g"}, false},
		"v4 world":                       {rules.SecGroupRule{Direction: "ingress", RemoteIPPrefix: "0.0.0.0/0"}, true},
		"v4 half":                        {rules.SecGroupRule{Direction: "ingress", RemoteIPPrefix: "128.0.0.0/1"}, true},
		"v6 spelled 0::/0":               {rules.SecGroupRule{Direction: "ingress", RemoteIPPrefix: "0::/0"}, true},
		"v4 slash 8":                     {rules.SecGroupRule{Direction: "ingress", RemoteIPPrefix: "10.0.0.0/8"}, false},
		"host":                           {rules.SecGroupRule{Direction: "ingress", RemoteIPPrefix: "192.0.2.1/32"}, false},
		"egress world":                   {rules.SecGroupRule{Direction: "egress", RemoteIPPrefix: "0.0.0.0/0"}, false},
		"egress null":                    {rules.SecGroupRule{Direction: "egress"}, false},
		"unparsable prefix fails closed": {rules.SecGroupRule{Direction: "ingress", RemoteIPPrefix: "nonsense"}, true},
		"prefix and group":               {rules.SecGroupRule{Direction: "ingress", RemoteIPPrefix: "0.0.0.0/0", RemoteGroupID: "g"}, true},
	} {
		if got := worldRule(c.r); got != c.want {
			t.Errorf("%s: worldRule = %v, want %v", name, got, c.want)
		}
	}
}

// Regression for the second review: attach must see a world-open group by any
// spelling, not only the two literal strings osvm writes.
func TestAttachRefusesWorldOpenGroupInAnySpelling(t *testing.T) {
	for name, rule := range map[string]string{
		"null-prefix": `{"id":"w","direction":"ingress","protocol":"udp","remote_ip_prefix":null,"remote_group_id":null,"port_range_min":51820,"port_range_max":51820}`,
		"v4-slash1":   `{"id":"w","direction":"ingress","protocol":"tcp","remote_ip_prefix":"0.0.0.0/1","port_range_min":443,"port_range_max":443},{"id":"w2","direction":"ingress","protocol":"tcp","remote_ip_prefix":"128.0.0.0/1","port_range_min":443,"port_range_max":443}`,
		"v6-0::/0":    `{"id":"w","direction":"ingress","protocol":"udp","remote_ip_prefix":"0::/0","port_range_min":51820,"port_range_max":51820}`,
	} {
		f := newFake(t)
		f.serversBody = `{"servers":[{"id":"s1","name":"vpn","security_groups":[{"name":"web"}]},{"id":"s2","name":"other","security_groups":[{"name":"x"}]}]}`
		f.groups = `{"security_groups":[{"id":"g1","name":"web","security_group_rules":[` + rule + `]}]}`
		_, err := run(cloudArg, "secgroup", "attach", "--group=web", "--server=other")
		if err == nil || !strings.Contains(err.Error(), "world-open") {
			t.Errorf("%s: attach accepted a world-open group on a second server: err=%v wrote=%v", name, err, f.created)
		}
		if len(f.created) != 0 {
			t.Errorf("%s: wrote %v", name, f.created)
		}
	}
}

// Regression for the second review: a world rule over a range keeps the port
// open; revoke must say so, delete nothing it did not write, and fail.
func TestWorldServiceRevokeReportsAWorldRangeRuleItLeaves(t *testing.T) {
	for name, rule := range map[string]string{
		"range":     `{"id":"r","direction":"ingress","protocol":"tcp","remote_ip_prefix":"0.0.0.0/0","port_range_min":1,"port_range_max":65535}`,
		"all ports": `{"id":"r","direction":"ingress","protocol":"tcp","remote_ip_prefix":"::/0"}`,
		"any proto": `{"id":"r","direction":"ingress","remote_ip_prefix":"0.0.0.0/1"}`,
		"null src":  `{"id":"r","direction":"ingress","protocol":"tcp","remote_ip_prefix":null,"port_range_min":20,"port_range_max":30}`,
	} {
		f := worldFake(t)
		f.groups = `{"security_groups":[{"id":"g1","name":"web","security_group_rules":[` + rule + `]}]}`
		out, err := run(cloudArg, "secgroup", "revoke", "--group=web", "--world-service", "--proto=tcp", "--port=22")
		if err == nil || !strings.Contains(err.Error(), "still cover the requested ports") {
			t.Errorf("%s: err = %v", name, err)
		}
		if !strings.Contains(out, "world rule LEFT: tcp/22 is still open to the world through id=r") || !strings.Contains(out, "delete it by hand") {
			t.Errorf("%s: output:\n%s", name, out)
		}
		if len(f.created) != 0 {
			t.Errorf("%s: deleted %v", name, f.created)
		}
	}
}

// A rule revoke deleted is not reported as left; a world rule of another
// protocol, another port, or one from a named source is not either.
func TestWorldServiceRevokeLeavesNoFalseReport(t *testing.T) {
	f := worldFake(t)
	f.groups = `{"security_groups":[{"id":"g1","name":"web","security_group_rules":[` +
		`{"id":"w4","direction":"ingress","protocol":"tcp","remote_ip_prefix":"0.0.0.0/0","port_range_min":22,"port_range_max":22},` +
		`{"id":"u1","direction":"ingress","protocol":"udp","remote_ip_prefix":"0.0.0.0/0","port_range_min":1,"port_range_max":65535},` +
		`{"id":"p1","direction":"ingress","protocol":"tcp","remote_ip_prefix":"0.0.0.0/0","port_range_min":23,"port_range_max":443},` +
		`{"id":"p2","direction":"ingress","protocol":"tcp","remote_ip_prefix":"198.51.100.0/24","port_range_min":1,"port_range_max":65535},` +
		`{"id":"p3","direction":"ingress","protocol":"tcp","remote_group_id":"other","port_range_min":1,"port_range_max":65535},` +
		`{"id":"p4","direction":"egress","protocol":"tcp","remote_ip_prefix":"0.0.0.0/0","port_range_min":1,"port_range_max":65535}]}]}`
	out, err := run(cloudArg, "secgroup", "revoke", "--group=web", "--world-service", "--proto=tcp", "--port=22")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Contains(out, "LEFT") || !strings.Contains(out, "rule deleted: tcp/22 from 0.0.0.0/0 in web id=w4") {
		t.Errorf("output:\n%s", out)
	}
}

func TestWorldServiceRevokeRefusals(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--group=web", "--world-service", "--world-acme", "--proto=tcp", "--port=80"}, "--world-acme and --world-service are exclusive"},
		{[]string{"--group=web", "--world-service", "--proto=tcp", "--port=443", "--from=192.168.1.94/32"}, "exclusive with --from"},
		{[]string{"--group=web", "--world-service", "--port=443"}, "--proto is required"},
		{[]string{"--group=web", "--world-service", "--proto=icmp", "--port=443"}, "tcp or udp"},
		{[]string{"--group=web", "--world-service", "--proto=tcp"}, "--port is required"},
		{[]string{"--group=web", "--world-service", "--proto=tcp", "--port=0"}, "out of range"},
		{[]string{"--world-service", "--proto=tcp", "--port=443"}, "--group is required"},
	} {
		f := worldFake(t)
		_, err := run(append([]string{cloudArg, "secgroup", "revoke"}, c.args...)...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: err = %v, want %q", c.args, err, c.want)
		}
		if len(f.created) != 0 {
			t.Errorf("%v: wrote %v", c.args, f.created)
		}
	}
}

func TestWorldServiceRevokeClosesAnyWorldRuleEvenOneAllowRefuses(t *testing.T) {
	f := worldFake(t)
	f.groups = `{"security_groups":[{"id":"g1","name":"web","security_group_rules":[` +
		`{"id":"w4","direction":"ingress","protocol":"tcp","remote_ip_prefix":"0.0.0.0/0","port_range_min":22,"port_range_max":22},` +
		`{"id":"w6","direction":"ingress","protocol":"tcp","remote_ip_prefix":"::/0","port_range_min":22,"port_range_max":22}]}]}`
	out, err := run(cloudArg, "secgroup", "revoke", "--group=web", "--world-service", "--proto=tcp", "--port=22")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"rule deleted: tcp/22 from 0.0.0.0/0 in web id=w4", "rule deleted: tcp/22 from ::/0 in web id=w6"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if len(f.created) != 2 {
		t.Errorf("deleted: %v", f.created)
	}
}

func TestWorldServiceRevokeSaysWhenNothingMatched(t *testing.T) {
	f := worldFake(t)
	f.groups = `{"security_groups":[{"id":"g1","name":"web","security_group_rules":[` +
		`{"id":"w4","direction":"ingress","protocol":"udp","remote_ip_prefix":"0.0.0.0/0","port_range_min":51820,"port_range_max":51820}]}]}`
	out, err := run(cloudArg, "secgroup", "revoke", "--group=web", "--world-service", "--proto=tcp", "--port=51820")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"no rule matched: tcp/51820 from 0.0.0.0/0 in web", "no rule matched: tcp/51820 from ::/0 in web"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if len(f.created) != 0 {
		t.Errorf("deleted: %v", f.created)
	}
}

const worldGroupBody = `{"security_groups":[{"id":"g1","name":"web","security_group_rules":[` +
	`{"id":"w4","direction":"ingress","protocol":"udp","remote_ip_prefix":"0.0.0.0/0","port_range_min":51820,"port_range_max":51820}]}]}`

func TestAttachRefusesAWorldOpenGroupAlreadyCarriedByAnotherServer(t *testing.T) {
	for name, rule := range map[string]string{
		"v4": `{"id":"w","direction":"ingress","protocol":"udp","remote_ip_prefix":"0.0.0.0/0","port_range_min":1,"port_range_max":1}`,
		"v6": `{"id":"w","direction":"ingress","protocol":"udp","remote_ip_prefix":"::/0","port_range_min":1,"port_range_max":1}`,
	} {
		f := newFake(t)
		f.serversBody = `{"servers":[{"id":"s1","name":"vpn","security_groups":[{"name":"web"}]},{"id":"s2","name":"other","security_groups":[{"name":"x"}]}]}`
		f.groups = `{"security_groups":[{"id":"g1","name":"web","security_group_rules":[` + rule + `]}]}`
		_, err := run(cloudArg, "secgroup", "attach", "--group=web", "--server=other")
		if err == nil || !strings.Contains(err.Error(), "world-open ingress rule") || !strings.Contains(err.Error(), `server "vpn" already carries it`) {
			t.Errorf("%s: err = %v", name, err)
		}
		if len(f.created) != 0 {
			t.Errorf("%s: wrote %v", name, f.created)
		}
	}
}

func TestAttachAllowsWorldOpenGroupOnItsOnlyServerAndPlainGroupsAnywhere(t *testing.T) {
	// the group's only carrier is the target itself: nothing changes for others
	f := newFake(t)
	f.serversBody = `{"servers":[{"id":"s1","name":"vpn","security_groups":[{"name":"web"}]},{"id":"s2","name":"other","security_groups":[{"name":"x"}]}]}`
	f.groups = worldGroupBody
	if _, err := run(cloudArg, "secgroup", "attach", "--group=web", "--server=vpn"); err != nil {
		t.Errorf("own server: %v", err)
	}
	// a group with only the default egress 0.0.0.0/0 rule is not world-open
	f = newFake(t)
	f.serversBody = `{"servers":[{"id":"s1","name":"vpn","security_groups":[{"name":"web"}]},{"id":"s2","name":"other","security_groups":[{"name":"x"}]}]}`
	f.groups = `{"security_groups":[{"id":"g1","name":"web","security_group_rules":[` +
		`{"id":"e","direction":"egress","protocol":"","remote_ip_prefix":"0.0.0.0/0"}]}]}`
	if _, err := run(cloudArg, "secgroup", "attach", "--group=web", "--server=other"); err != nil {
		t.Errorf("egress only: %v", err)
	}
}

func TestWorldServiceRefusesAGroupNotCarriedByExactlyOneServer(t *testing.T) {
	for name, servers := range map[string]string{
		"two":  `{"servers":[{"id":"s1","name":"a","security_groups":[{"name":"web"}]},{"id":"s2","name":"b","security_groups":[{"name":"web"}]}]}`,
		"none": `{"servers":[{"id":"s1","name":"a","security_groups":[{"name":"other"}]}]}`,
	} {
		f := worldFake(t)
		f.serversBody = servers
		_, err := run(cloudArg, "secgroup", "allow", "--group=web", "--world-service", "--proto=tcp", "--port=443")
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
	out, err := run(cloudArg, "secgroup", "revoke", "--group=web", "--world-service", "--proto=udp", "--port=51820")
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

// Regression for the third review (F1): Neutron accepts the protocol as a
// name in any case, an IANA number, "any" or null; each of those world rules
// keeps the port open, so revoke reports it and fails.
func TestWorldServiceRevokeReportsWorldRulesInEveryProtocolSpelling(t *testing.T) {
	for name, rule := range map[string]string{
		"proto 6 single port": `{"id":"r","direction":"ingress","protocol":"6","remote_ip_prefix":"0.0.0.0/0","port_range_min":443,"port_range_max":443}`,
		"proto 6 range":       `{"id":"r","direction":"ingress","protocol":"6","remote_ip_prefix":"0.0.0.0/0","port_range_min":1,"port_range_max":65535}`,
		"proto any":           `{"id":"r","direction":"ingress","protocol":"any","remote_ip_prefix":"::/0"}`,
		"proto 0":             `{"id":"r","direction":"ingress","protocol":"0","remote_ip_prefix":"0.0.0.0/0"}`,
		"proto TCP upper":     `{"id":"r","direction":"ingress","protocol":"TCP","remote_ip_prefix":"0.0.0.0/0","port_range_min":443,"port_range_max":443}`,
		"proto null":          `{"id":"r","direction":"ingress","protocol":null,"remote_ip_prefix":"0.0.0.0/0"}`,
		"min only":            `{"id":"r","direction":"ingress","protocol":"tcp","remote_ip_prefix":"0.0.0.0/0","port_range_min":443,"port_range_max":null}`,
	} {
		f := worldFake(t)
		f.groups = `{"security_groups":[{"id":"g1","name":"web","security_group_rules":[` + rule + `]}]}`
		out, err := run(cloudArg, "secgroup", "revoke", "--group=web", "--world-service", "--proto=tcp", "--port=443")
		if err == nil || !strings.Contains(out, "world rule LEFT: tcp/443") {
			t.Errorf("%s: err=%v output:\n%s", name, err, out)
		}
		if len(f.created) != 0 {
			t.Errorf("%s: deleted %v", name, f.created)
		}
	}
}

// Other protocols and ports are not covered, whatever the spelling.
func TestWorldServiceRevokeIgnoresOtherProtocolSpellingsAndPorts(t *testing.T) {
	f := worldFake(t)
	f.groups = `{"security_groups":[{"id":"g1","name":"web","security_group_rules":[` +
		`{"id":"a","direction":"ingress","protocol":"17","remote_ip_prefix":"0.0.0.0/0"},` +
		`{"id":"b","direction":"ingress","protocol":"UDP","remote_ip_prefix":"0.0.0.0/0","port_range_min":1,"port_range_max":65535},` +
		`{"id":"c","direction":"ingress","protocol":"icmp","remote_ip_prefix":"0.0.0.0/0"},` +
		`{"id":"d","direction":"ingress","protocol":"6","remote_ip_prefix":"0.0.0.0/0","port_range_min":80,"port_range_max":442}]}]}`
	out, err := run(cloudArg, "secgroup", "revoke", "--group=web", "--world-service", "--proto=tcp", "--port=443")
	if err != nil || strings.Contains(out, "LEFT") {
		t.Errorf("err=%v output:\n%s", err, out)
	}
}

// F2: a prefix osvm cannot parse is read as world, never passed.
func TestWorldRuleFailsClosedOnUnparsablePrefix(t *testing.T) {
	for _, p := range []string{"0/0", "0.0.0.0/00", "0.0.0.0", "::/0%eth0", " 0.0.0.0/0", "0.0.0.0/0 "} {
		if !worldRule(rules.SecGroupRule{Direction: "ingress", RemoteIPPrefix: p}) {
			t.Errorf("worldRule(%q) = false (fails open)", p)
		}
	}
}

func TestRuleProtoAndCoversPort(t *testing.T) {
	for in, want := range map[string]string{"": "any", "0": "any", "any": "any", "ANY": "any", "6": "tcp", "TCP": "tcp", "17": "udp", "Udp": "udp", "1": "1", "icmp": "icmp",
		"06": "tcp", "006": "tcp", "+6": "tcp", " 6": "tcp", "6 ": "tcp", "00": "any", "017": "udp", "+17": "udp", "7": "7",
		"6x": protoUnknown, "1_7": protoUnknown, "٦": protoUnknown, "tcp ": protoUnknown, "-": protoUnknown} {
		if got := ruleProto(in); got != want {
			t.Errorf("ruleProto(%q) = %q, want %q", in, got, want)
		}
	}
	for name, c := range map[string]struct {
		lo, hi, p int
		want      bool
	}{
		"none": {0, 0, 22, true}, "exact": {22, 22, 22, true}, "below": {23, 30, 22, false}, "above": {10, 21, 22, false},
		"inside": {1, 65535, 22, true}, "min only covers": {22, 0, 443, true}, "min only above": {500, 0, 443, false},
	} {
		if got := coversPort(rules.SecGroupRule{PortRangeMin: c.lo, PortRangeMax: c.hi}, c.p); got != c.want {
			t.Errorf("%s: coversPort = %v, want %v", name, got, c.want)
		}
	}
}

// D1: Neutron stores a numeric protocol as typed, so "06", "+6", " 6" and
// "017" reach osvm; a protocol osvm cannot classify is treated as matching.
func TestWorldServiceRevokeReadsNonCanonicalProtocolNumbers(t *testing.T) {
	for proto, want := range map[string]string{"06": "tcp", "006": "tcp", "+6": "tcp", " 6": "tcp", "6 ": "tcp", "00": "tcp", "017": "udp", "+17": "udp", "1_7": "udp", "6x": "udp", "٦": "tcp"} {
		f := worldFake(t)
		f.groups = `{"security_groups":[{"id":"g1","name":"web","security_group_rules":[{"id":"r","direction":"ingress","protocol":"` + proto + `","remote_ip_prefix":"0.0.0.0/0","port_range_min":443,"port_range_max":443}]}]}`
		out, err := run(cloudArg, "secgroup", "revoke", "--group=web", "--world-service", "--proto="+want, "--port=443")
		if err == nil || !strings.Contains(out, "world rule LEFT") {
			t.Errorf("proto %q: err=%v, %s/443 stays world-open; output:\n%s", proto, err, want, out)
		}
	}
	// a number that is another protocol is not ours to report
	f := worldFake(t)
	f.groups = `{"security_groups":[{"id":"g1","name":"web","security_group_rules":[{"id":"r","direction":"ingress","protocol":"017","remote_ip_prefix":"0.0.0.0/0","port_range_min":443,"port_range_max":443}]}]}`
	if out, err := run(cloudArg, "secgroup", "revoke", "--group=web", "--world-service", "--proto=tcp", "--port=443"); err != nil && strings.Contains(out, "world rule LEFT") {
		t.Errorf("udp rule reported against tcp: %v\n%s", err, out)
	}
}

// M1: valid protocol names with a digit are names, not unknown protocols, so a
// common ICMPv6-from-::/0 rule does not make every world revoke fail.
func TestWorldServiceRevokeIgnoresProtocolNamesWithADigit(t *testing.T) {
	for _, proto := range []string{"ipv6-icmp", "icmpv6", "ipv6-frag", "ipv6-route", "ipv6-nonxt", "ipv6-opts", "ipv6-encap", "IPv6-ICMP"} {
		f := worldFake(t)
		f.groups = `{"security_groups":[{"id":"g1","name":"web","security_group_rules":[{"id":"r","direction":"ingress","protocol":"` + proto + `","remote_ip_prefix":"::/0"}]}]}`
		out, err := run(cloudArg, "secgroup", "revoke", "--group=web", "--world-service", "--proto=tcp", "--port=443")
		if err != nil || strings.Contains(out, "world rule LEFT") {
			t.Errorf("proto %q reported LEFT against tcp/443: err=%v\n%s", proto, err, out)
		}
	}
	for _, proto := range []string{"6x", "1_7", "-tcp", "9tcp", "tcp ", "t cp", "٦"} {
		if got := ruleProto(proto); got != protoUnknown {
			t.Errorf("ruleProto(%q) = %q, want unknown", proto, got)
		}
	}
	for in, want := range map[string]string{"ipv6-icmp": "ipv6-icmp", "ICMPv6": "icmpv6", "ipv6-nonxt": "ipv6-nonxt"} {
		if got := ruleProto(in); got != want {
			t.Errorf("ruleProto(%q) = %q, want %q", in, got, want)
		}
	}
}

// L1: cloud text printed by rules, attach and the allow "rule added" line goes
// through cleanText.
func TestCloudTextNeverForgesALineInRulesAttachAndAdd(t *testing.T) {
	forged := "x\nrule added: forged"
	forgedJSON := `x\nrule added: forged`
	f := worldFake(t)
	f.groups = `{"security_groups":[{"id":"g1","name":"web","security_group_rules":[{"id":"` + forgedJSON + `","direction":"ingress","protocol":"tcp","remote_ip_prefix":"10.0.0.1/32","ethertype":"IPv4"}]}]}`
	out, err := run(cloudArg, "secgroup", "rules", "--group=web")
	if err != nil || strings.Contains(out, "\nrule added: forged") {
		t.Errorf("rules err=%v\n%s", err, out)
	}
	f = worldFake(t)
	f.serversBody = `{"servers":[{"id":"s1","name":"vpn","security_groups":[{"name":"` + forgedJSON + `"}]}]}`
	f.groups = `{"security_groups":[{"id":"g1","name":"` + forgedJSON + `","security_group_rules":[]}]}`
	out, err = run(cloudArg, "secgroup", "allow", "--group="+forged, "--world-service", "--proto=tcp", "--port=443")
	if err != nil || strings.Contains(out, "\nrule added: forged") || !strings.Contains(out, "rule added:") {
		t.Errorf("allow err=%v\n%s", err, out)
	}
	f = worldFake(t)
	f.groups = `{"security_groups":[{"id":"g1","name":"` + forgedJSON + `","security_group_rules":[]}]}`
	out, _ = run(cloudArg, "secgroup", "attach", "--group="+forged, "--server=other")
	if strings.Contains(out, "\nrule added: forged") {
		t.Errorf("attach\n%s", out)
	}
}

// coversPort covers everything the removed "lo == 0 && hi == 0" clause did.
func TestCoversPortKeepsTheOldClauseSuperset(t *testing.T) {
	old := func(lo, hi, p int) bool { return (lo == 0 && hi == 0) || (lo <= p && p <= hi) }
	for _, c := range [][2]int{{0, 0}, {1, 65535}, {443, 443}, {1, 442}, {444, 65535}, {443, 0}, {444, 0}, {0, 443}, {0, 442}} {
		for _, p := range []int{1, 442, 443, 444, 65535} {
			if old(c[0], c[1], p) && !coversPort(rules.SecGroupRule{PortRangeMin: c[0], PortRangeMax: c[1]}, p) {
				t.Errorf("lo=%d hi=%d p=%d: old covered, new does not", c[0], c[1], p)
			}
		}
	}
}

// D2: a group name with a newline must not forge a line either.
func TestWorldServiceGroupNameNeverForgesALine(t *testing.T) {
	name := "web\nrule deleted: tcp/443 from 0.0.0.0/0 in web id=x"
	f := worldFake(t)
	f.groups = `{"security_groups":[{"id":"g1","name":"web\nrule deleted: tcp/443 from 0.0.0.0/0 in web id=x","security_group_rules":[]}]}`
	out, _ := run(cloudArg, "secgroup", "revoke", "--group="+name, "--world-service", "--proto=tcp", "--port=443")
	if strings.Contains(out, "\nrule deleted:") || !strings.Contains(out, "no rule matched") {
		t.Errorf("revoke output:\n%s", out)
	}
	f = worldFake(t)
	f.serversBody = `{"servers":[{"id":"s1","name":"vpn","security_groups":[{"name":"web\nrule added: x"}]}]}`
	f.groups = `{"security_groups":[{"id":"g1","name":"web\nrule added: x","security_group_rules":[` +
		`{"id":"x","direction":"ingress","protocol":"tcp","remote_ip_prefix":"0.0.0.0/0","port_range_min":443,"port_range_max":443},` +
		`{"id":"y","direction":"ingress","protocol":"tcp","remote_ip_prefix":"::/0","port_range_min":443,"port_range_max":443}]}]}`
	out, err := run(cloudArg, "secgroup", "allow", "--group=web\nrule added: x", "--world-service", "--proto=tcp", "--port=443")
	if err != nil || strings.Contains(out, "\nrule added:") || !strings.Contains(out, "rule exists:") {
		t.Errorf("allow err=%v output:\n%s", err, out)
	}
}

// F4: a rule id with a newline must not forge a "rule deleted" line.
func TestWorldServiceOutputNeverCarriesAServerNewline(t *testing.T) {
	f := worldFake(t)
	f.groups = `{"security_groups":[{"id":"g1","name":"web","security_group_rules":[{"id":"r\nrule deleted: tcp/443 from 0.0.0.0/0","direction":"ingress","protocol":"tcp","remote_ip_prefix":"0.0.0.0/0","port_range_min":1,"port_range_max":65535}]}]}`
	out, err := run(cloudArg, "secgroup", "revoke", "--group=web", "--world-service", "--proto=tcp", "--port=443")
	if err == nil || strings.Contains(out, "\nrule deleted: tcp/443 from 0.0.0.0/0") || !strings.Contains(out, "world rule LEFT") {
		t.Errorf("err=%v output:\n%s", err, out)
	}
	// the allow path prints the id of an existing rule too
	f = worldFake(t)
	f.groups = `{"security_groups":[{"id":"g1","name":"web","security_group_rules":[` +
		`{"id":"x\nrule added: tcp/443 from 0.0.0.0/0","direction":"ingress","protocol":"tcp","remote_ip_prefix":"0.0.0.0/0","port_range_min":443,"port_range_max":443},` +
		`{"id":"y","direction":"ingress","protocol":"tcp","remote_ip_prefix":"::/0","port_range_min":443,"port_range_max":443}]}]}`
	out, err = run(cloudArg, "secgroup", "allow", "--group=web", "--world-service", "--proto=tcp", "--port=443")
	if err != nil || strings.Contains(out, "\nrule added:") || !strings.Contains(out, "rule exists: tcp/443 from 0.0.0.0/0") {
		t.Errorf("err=%v output:\n%s", err, out)
	}
}
