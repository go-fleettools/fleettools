package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/layer3/floatingips"
)

// neutron is a small stateful Neutron for the floating verb: ports, routers and
// floating IPs, with the filters the verb uses and the writes it makes.
type neutron struct {
	mu      sync.Mutex
	ports   []map[string]any
	routers map[string]string // router id -> external network id ("" = no gateway)
	fips    []map[string]any
	writes  []string       // "METHOD path body" of every write
	failAt  map[string]int // "METHOD path" -> the call number that answers 500
	// failFrom: "METHOD path" -> the call number from which every call answers 500
	failFrom map[string]int
	calls    map[string]int
	reads    int      // GETs of one floating IP so far
	states   []string // status of successive single GETs; the last repeats
	nextID   int
}

func port(id, device, owner string, subnets ...string) map[string]any {
	var ips []map[string]string
	for _, s := range subnets {
		ips = append(ips, map[string]string{"subnet_id": s, "ip_address": "192.168.1.94"})
	}
	return map[string]any{"id": id, "device_id": device, "device_owner": owner, "network_id": "n1", "fixed_ips": ips}
}

func fip(id, addr, net, portID string) map[string]any {
	return map[string]any{"id": id, "floating_ip_address": addr, "floating_network_id": net, "port_id": portID, "status": "DOWN",
		"project_id": fakeProject, "tenant_id": fakeProject, "revision_number": 1}
}

// fakeProject is the project of the fake cloud's token.
const fakeProject = "p1"

// newNeutron installs a world where server s1 (vm) has port p1 on subnet sub1,
// served by router r1 whose gateway is on external network ext1.
func newNeutron(t *testing.T) (*fakeCloud, *neutron) {
	t.Helper()
	fakeClock(t)
	f := newFake(t)
	n := &neutron{
		ports: []map[string]any{
			port("p1", "s1", "compute:nova", "sub1"),
			port("ri1", "r1", "network:router_interface", "sub1"),
		},
		routers: map[string]string{"r1": "ext1"},
		failAt:  map[string]int{}, failFrom: map[string]int{},
		calls:  map[string]int{},
		states: []string{"DOWN", "ACTIVE"},
	}
	f.override = n.handle
	return f, n
}

func (n *neutron) reply(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

func (n *neutron) find(id string) map[string]any {
	for _, f := range n.fips {
		if f["id"] == id {
			return f
		}
	}
	return nil
}

func (n *neutron) handle(w http.ResponseWriter, r *http.Request) bool {
	const base = "/network/v2.0/"
	if !strings.HasPrefix(r.URL.Path, base+"ports") && !strings.HasPrefix(r.URL.Path, base+"routers") && !strings.HasPrefix(r.URL.Path, base+"floatingips") {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	key := r.Method + " " + r.URL.Path
	n.calls[key]++
	if at, ok := n.failAt[key]; ok && n.calls[key] == at || n.calls[key] >= n.failFrom[key] && n.failFrom[key] > 0 {
		n.reply(w, 500, map[string]string{"error": "boom"})
		return true
	}
	q := r.URL.Query()
	rest := strings.TrimPrefix(r.URL.Path, base)
	switch {
	case rest == "ports":
		out := []map[string]any{}
		for _, p := range n.ports {
			if (q.Get("device_id") == "" || p["device_id"] == q.Get("device_id")) &&
				(q.Get("device_owner") == "" || p["device_owner"] == q.Get("device_owner")) &&
				(q.Get("network_id") == "" || p["network_id"] == q.Get("network_id")) {
				out = append(out, p)
			}
		}
		n.reply(w, 200, map[string]any{"ports": out})
	case strings.HasPrefix(rest, "routers/"):
		id := strings.TrimPrefix(rest, "routers/")
		ext, ok := n.routers[id]
		if !ok {
			n.reply(w, 404, map[string]string{"error": "no router"})
			return true
		}
		router := map[string]any{"id": id}
		if ext != "" {
			router["external_gateway_info"] = map[string]string{"network_id": ext}
		}
		n.reply(w, 200, map[string]any{"router": router})
	case rest == "floatingips" && r.Method == "GET":
		out := []map[string]any{}
		for _, f := range n.fips {
			if (q.Get("port_id") == "" || f["port_id"] == q.Get("port_id")) &&
				(q.Get("floating_network_id") == "" || f["floating_network_id"] == q.Get("floating_network_id")) &&
				(q.Get("project_id") == "" || f["project_id"] == q.Get("project_id")) {
				out = append(out, f)
			}
		}
		n.reply(w, 200, map[string]any{"floatingips": out})
	case rest == "floatingips" && r.Method == "POST":
		var in struct {
			F map[string]string `json:"floatingip"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		n.writes = append(n.writes, fmt.Sprintf("POST %s net=%s port=%s", r.URL.Path, in.F["floating_network_id"], in.F["port_id"]))
		n.nextID++
		f := fip(fmt.Sprintf("new%d", n.nextID), "203.0.113.99", in.F["floating_network_id"], in.F["port_id"])
		n.fips = append(n.fips, f)
		n.reply(w, 201, map[string]any{"floatingip": f})
	default: // floatingips/<id>
		id := strings.TrimPrefix(rest, "floatingips/")
		f := n.find(id)
		if f == nil {
			n.reply(w, 404, map[string]string{"error": "no floating IP"})
			return true
		}
		switch r.Method {
		case "GET":
			i := min(n.reads, len(n.states)-1)
			n.reads++
			g := map[string]any{}
			for k, v := range f {
				g[k] = v
			}
			g["status"] = n.states[i]
			n.reply(w, 200, map[string]any{"floatingip": g})
		case "PUT":
			var in struct {
				F map[string]*string `json:"floatingip"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if m := r.Header.Get("If-Match"); m != "" && m != fmt.Sprintf("revision_number=%v", f["revision_number"]) {
				n.reply(w, 412, map[string]string{"error": "revision mismatch"})
				return true
			}
			target := "<null>"
			// Neutron moves an associated address to the new port, and bumps the
			// revision on every change: only If-Match protects a concurrent taker.
			f["port_id"] = ""
			if p := in.F["port_id"]; p != nil {
				target, f["port_id"] = *p, *p
			}
			f["revision_number"] = f["revision_number"].(int) + 1
			n.writes = append(n.writes, fmt.Sprintf("PUT %s port=%s", r.URL.Path, target))
			n.reply(w, 200, map[string]any{"floatingip": f})
		case "DELETE":
			if m := r.Header.Get("If-Match"); m != "" && m != fmt.Sprintf("revision_number=%v", f["revision_number"]) {
				n.reply(w, 412, map[string]string{"error": "revision mismatch"})
				return true
			}
			n.writes = append(n.writes, "DELETE "+r.URL.Path)
			var keep []map[string]any
			for _, g := range n.fips {
				if g["id"] != id {
					keep = append(keep, g)
				}
			}
			n.fips = keep
			w.WriteHeader(204)
		}
	}
	return true
}

func (n *neutron) written() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.writes...)
}

func floatArgs(extra ...string) []string {
	return append([]string{cloudArg, "floating", "assign", "--server-id=s1", "--server-name=vm"}, extra...)
}

func releaseArgs(extra ...string) []string {
	return append([]string{cloudArg, "floating", "release", "--server-id=s1", "--server-name=vm"}, extra...)
}

func TestFloatingAssignHasNoReleaseFlags(t *testing.T) {
	for _, fl := range []string{"--release", "--delete"} {
		if _, err := run(floatArgs(fl)...); err == nil || !strings.Contains(err.Error(), "unknown flag: "+fl) {
			t.Errorf("assign %s: %v", fl, err)
		}
	}
}

func TestFloatingReuseDryRunChangesNothing(t *testing.T) {
	_, n := newNeutron(t)
	n.fips = []map[string]any{
		fip("f-b", "203.0.113.20", "ext1", ""),
		fip("f-a", "203.0.113.9", "ext1", ""),   // the lowest (numerically, not as a string)
		fip("f-x", "198.51.100.1", "ext2", ""),  // other network: never taken
		fip("f-t", "203.0.113.1", "ext1", "p7"), // assigned: never taken
	}
	out, err := run(floatArgs()...)
	if err != nil {
		t.Fatal(err, out)
	}
	for _, want := range []string{"project: demo", "plan: reuse floating IP 203.0.113.9 id=f-a (lowest of 2 unassigned on network ext1)", "associate it with server vm id=s1 port=p1", "dry run: nothing changed; pass --confirm to act"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if w := n.written(); len(w) != 0 {
		t.Fatalf("a dry run wrote: %v", w)
	}
}

func TestFloatingReuseConfirm(t *testing.T) {
	_, n := newNeutron(t)
	n.fips = []map[string]any{fip("f-b", "203.0.113.20", "ext1", ""), fip("f-a", "203.0.113.9", "ext1", "")}
	out, err := run(floatArgs("--confirm")...)
	if err != nil {
		t.Fatal(err, out)
	}
	if !strings.Contains(out, "floating IP: 203.0.113.9 id=f-a server=vm") {
		t.Errorf("address not printed:\n%s", out)
	}
	if w := n.written(); len(w) != 1 || w[0] != "PUT /network/v2.0/floatingips/f-a port=p1" {
		t.Fatalf("writes = %v", w)
	}
	if n.reads < 2 {
		t.Errorf("did not wait for ACTIVE: %d read(s)", n.reads)
	}
}

func TestFloatingAllocate(t *testing.T) {
	_, n := newNeutron(t)
	out, err := run(floatArgs()...)
	if err != nil || !strings.Contains(out, "plan: allocate a floating IP from network ext1") || len(n.written()) != 0 {
		t.Fatalf("dry run: %v %q %v", err, out, n.written())
	}
	out, err = run(floatArgs("--confirm")...)
	if err != nil {
		t.Fatal(err, out)
	}
	if w := n.written(); len(w) != 1 || w[0] != "POST /network/v2.0/floatingips net=ext1 port=p1" {
		t.Fatalf("writes = %v", w)
	}
	if !strings.Contains(out, "floating IP: 203.0.113.99 id=new1 server=vm") {
		t.Errorf("address not printed:\n%s", out)
	}
}

func TestFloatingDistributedRouterAndGatewaylessRouter(t *testing.T) {
	_, n := newNeutron(t)
	n.ports = []map[string]any{
		port("p1", "s1", "compute:nova", "sub1"),
		port("ri1", "r1", "network:router_interface_distributed", "sub1"),
		port("ri2", "r2", "network:router_interface", "sub1"), // no gateway: ignored
		port("ri3", "r3", "network:router_interface", "sub9"), // another subnet: ignored
	}
	n.routers = map[string]string{"r1": "ext1", "r2": "", "r3": "ext9"}
	out, err := run(floatArgs()...)
	if err != nil || !strings.Contains(out, "allocate a floating IP from network ext1") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestFloatingWaitFailures(t *testing.T) {
	_, n := newNeutron(t)
	n.states = []string{"ERROR"}
	if _, err := run(floatArgs("--confirm")...); err == nil || !strings.Contains(err.Error(), "ended in status error") {
		t.Fatalf("error status: %v", err)
	}
	n.states, n.fips = []string{"DOWN"}, nil
	if _, err := run(floatArgs("--confirm", "--timeout=30s")...); err == nil || !strings.Contains(err.Error(), "still down after 30s") {
		t.Fatalf("never active: %v", err)
	}
}

func TestFloatingRefusals(t *testing.T) {
	tests := []struct {
		name  string
		setup func(n *neutron, f *fakeCloud)
		args  []string
		want  string
	}{
		{"no cloud", nil, []string{"floating", "assign", "--server-id=s1", "--server-name=vm"}, "--cloud is required"},
		{"no id", nil, []string{cloudArg, "floating", "assign", "--server-name=vm"}, "--server-id and --server-name are required"},
		{"no name", nil, []string{cloudArg, "floating", "assign", "--server-id=s1"}, "--server-id and --server-name are required"},
		{"wildcard id", nil, []string{cloudArg, "floating", "assign", "--server-id=s*", "--server-name=vm"}, "no wildcard"},
		{"wildcard name", nil, []string{cloudArg, "floating", "assign", "--server-id=s1", "--server-name=*"}, "no wildcard"},
		{"bad timeout", nil, floatArgs("--timeout=0s"), "--timeout must be positive"},
		{"unknown id", nil, []string{cloudArg, "floating", "assign", "--server-id=nope", "--server-name=vm"}, `no server has id "nope"`},
		{"name mismatch", nil, []string{cloudArg, "floating", "assign", "--server-id=s1", "--server-name=other"}, `is named "vm", not "other"`},
		{"no port", func(n *neutron, _ *fakeCloud) { n.ports = nil }, floatArgs(), "has 0 ports, exactly one is required"},
		{"two ports", func(n *neutron, _ *fakeCloud) { n.ports = append(n.ports, port("p2", "s1", "compute:nova", "sub2")) }, floatArgs(), "has 2 ports, exactly one is required"},
		{"already has one", func(n *neutron, _ *fakeCloud) { n.fips = []map[string]any{fip("f1", "203.0.113.5", "ext1", "p1")} }, floatArgs(), "already has floating IP 203.0.113.5"},
		{"no router", func(n *neutron, _ *fakeCloud) { n.ports = n.ports[:1] }, floatArgs(), "no router with an external gateway"},
		{"router without gateway", func(n *neutron, _ *fakeCloud) { n.routers["r1"] = "" }, floatArgs(), "no router with an external gateway"},
		{"two external networks", func(n *neutron, _ *fakeCloud) {
			n.ports = append(n.ports, port("ri2", "r2", "network:router_interface", "sub1"))
			n.routers["r2"] = "ext2"
		}, floatArgs(), "reaches several external networks (ext1, ext2)"},
		{"release without one", nil, releaseArgs(), "has no floating IP: nothing to release"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, n := newNeutron(t)
			if tc.setup != nil {
				tc.setup(n, f)
			}
			_, err := run(append(tc.args, "--confirm")...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if w := n.written(); len(w) != 0 {
				t.Fatalf("a refusal still wrote: %v", w)
			}
		})
	}
}

func TestFloatingReleaseDryRunAndConfirm(t *testing.T) {
	_, n := newNeutron(t)
	n.fips = []map[string]any{fip("f1", "203.0.113.5", "ext1", "p1")}
	out, err := run(releaseArgs()...)
	if err != nil || !strings.Contains(out, "plan: disassociate floating IP 203.0.113.5 id=f1 from server vm id=s1") ||
		strings.Contains(out, "plan: delete") || !strings.Contains(out, "dry run: nothing changed") || len(n.written()) != 0 {
		t.Fatalf("dry run: %v\n%s %v", err, out, n.written())
	}
	out, err = run(releaseArgs("--confirm")...)
	if err != nil || !strings.Contains(out, "floating IP released: 203.0.113.5 id=f1 (kept in the project)") {
		t.Fatalf("%v\n%s", err, out)
	}
	if w := n.written(); len(w) != 1 || w[0] != "PUT /network/v2.0/floatingips/f1 port=<null>" {
		t.Fatalf("writes = %v", w)
	}
	if n.find("f1") == nil {
		t.Fatal("the address was deleted without --delete")
	}
}

func TestFloatingReleaseDelete(t *testing.T) {
	_, n := newNeutron(t)
	n.fips = []map[string]any{fip("f1", "203.0.113.5", "ext1", "p1")}
	out, err := run(releaseArgs("--delete")...)
	if err != nil || !strings.Contains(out, "plan: delete floating IP 203.0.113.5 id=f1") || len(n.written()) != 0 {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	out, err = run(releaseArgs("--delete", "--confirm")...)
	if err != nil || !strings.Contains(out, "floating IP deleted: 203.0.113.5 id=f1") {
		t.Fatalf("%v\n%s", err, out)
	}
	if w := n.written(); len(w) != 2 || w[1] != "DELETE /network/v2.0/floatingips/f1" {
		t.Fatalf("writes = %v", w)
	}
}

func TestFloatingServiceFailures(t *testing.T) {
	const fips = "GET /network/v2.0/floatingips"
	tests := []struct {
		name  string
		setup func(n *neutron)
		key   string
		at    int
		args  []string
		want  string
	}{
		{"ports list", nil, "GET /network/v2.0/ports", 1, floatArgs("--confirm"), "500"},
		{"fips of the port", nil, fips, 1, floatArgs("--confirm"), "500"},
		{"interface list", nil, "GET /network/v2.0/ports", 2, floatArgs("--confirm"), "500"},
		{"distributed interface list", nil, "GET /network/v2.0/ports", 3, floatArgs("--confirm"), "500"},
		{"router read", nil, "GET /network/v2.0/routers/r1", 1, floatArgs("--confirm"), "router r1"},
		{"fips of the network", nil, fips, 2, floatArgs("--confirm"), "500"},
		{"create", nil, "POST /network/v2.0/floatingips", 1, floatArgs("--confirm"), "floating IP for server vm"},
		{"reuse", func(n *neutron) { n.fips = []map[string]any{fip("f1", "203.0.113.5", "ext1", "")} }, "PUT /network/v2.0/floatingips/f1", 1, floatArgs("--confirm"), "floating IP for server vm"},
		{"reuse re-read", func(n *neutron) { n.fips = []map[string]any{fip("f1", "203.0.113.5", "ext1", "")} }, "GET /network/v2.0/floatingips/f1", 1, floatArgs("--confirm"), "500"},
		{"wait read", nil, "GET /network/v2.0/floatingips/new1", -1, floatArgs("--confirm"), "floating IP 203.0.113.99: "},
		{"wait read cause", nil, "GET /network/v2.0/floatingips/new1", -1, floatArgs("--confirm"), "500"},
		{"release", func(n *neutron) { n.fips = []map[string]any{fip("f1", "203.0.113.5", "ext1", "p1")} }, "PUT /network/v2.0/floatingips/f1", 1, releaseArgs("--confirm"), "disassociate floating IP 203.0.113.5"},
		{"release re-read", func(n *neutron) { n.fips = []map[string]any{fip("f1", "203.0.113.5", "ext1", "p1")} }, "GET /network/v2.0/floatingips/f1", 1, releaseArgs("--confirm"), "read floating IP id=f1"},
		{"release delete re-read", func(n *neutron) { n.fips = []map[string]any{fip("f1", "203.0.113.5", "ext1", "p1")} }, "GET /network/v2.0/floatingips/f1", 2, releaseArgs("--delete", "--confirm"), "read floating IP id=f1"},
		{"release delete", func(n *neutron) { n.fips = []map[string]any{fip("f1", "203.0.113.5", "ext1", "p1")} }, "DELETE /network/v2.0/floatingips/f1", 1, releaseArgs("--delete", "--confirm"), "delete floating IP 203.0.113.5"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, n := newNeutron(t)
			if tc.setup != nil {
				tc.setup(n)
			}
			if tc.at < 0 { // every call from the first on
				n.failFrom[tc.key] = 1
			} else {
				n.failAt[tc.key] = tc.at
			}
			if _, err := run(tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestFloatingConnectFailure(t *testing.T) {
	f, _ := newNeutron(t)
	f.denyAuth = true
	if _, err := run(floatArgs()...); err == nil {
		t.Fatal("an authentication failure was not reported")
	}
}

func TestFloatingServersListFailure(t *testing.T) {
	f, _ := newNeutron(t)
	f.fail["GET /compute/v2.1/servers/detail"] = 0
	if _, err := run(floatArgs()...); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("a failing server listing was not reported as such: %v", err)
	}
}

// An admin token lists every project's floating IPs: the listing is scoped to
// the token's project, so another project's reserved address is never taken.
func TestFloatingNeverTakesAnotherProjectsAddress(t *testing.T) {
	f, n := newNeutron(t)
	other := fip("f-other", "203.0.113.2", "ext1", "")
	other["project_id"], other["tenant_id"] = "someone-else", "someone-else"
	n.fips = []map[string]any{fip("f-mine", "203.0.113.50", "ext1", ""), other}
	var scoped string
	inner := f.override
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "GET" && r.URL.Path == "/network/v2.0/floatingips" && r.URL.Query().Get("floating_network_id") != "" {
			scoped = r.URL.Query().Get("project_id")
		}
		return inner(w, r)
	}
	out, err := run(floatArgs("--confirm")...)
	if err != nil {
		t.Fatal(err, out)
	}
	if scoped != fakeProject {
		t.Errorf("the listing is scoped to project %q, want %q", scoped, fakeProject)
	}
	if w := n.written(); len(w) != 1 || w[0] != "PUT /network/v2.0/floatingips/f-mine port=p1" {
		t.Fatalf("writes = %v", w)
	}
	// only another project's address exists: allocate, never reuse it
	n.fips = []map[string]any{other}
	n.writes = nil
	if out, err = run(floatArgs("--confirm")...); err != nil {
		t.Fatal(err, out)
	}
	if w := n.written(); len(w) != 1 || !strings.HasPrefix(w[0], "POST ") {
		t.Fatalf("writes = %v", w)
	}
}

// freeFloating checks the project itself, whatever the listing returned.
func TestFreeFloatingFiltersByProject(t *testing.T) {
	all := []floatingips.FloatingIP{
		{ID: "a", FloatingIP: "203.0.113.2", ProjectID: "other"},
		{ID: "b", FloatingIP: "203.0.113.9", ProjectID: "mine"},
		{ID: "c", FloatingIP: "203.0.113.3", ProjectID: "mine", PortID: "px"},
		{ID: "d", FloatingIP: "203.0.113.4", ProjectID: "mine"},
	}
	free, err := freeFloating(all, "mine")
	if err != nil || len(free) != 2 || free[0].ID != "d" || free[1].ID != "b" {
		t.Fatalf("free = %v, %v", free, err)
	}
}

func TestFloatingRefusesAMalformedAddress(t *testing.T) {
	_, n := newNeutron(t)
	n.fips = []map[string]any{fip("f-bad", "not-an-ip", "ext1", ""), fip("f-ok", "203.0.113.9", "ext1", "")}
	_, err := run(floatArgs("--confirm")...)
	if err == nil || !strings.Contains(err.Error(), `"not-an-ip", which is not an IP address`) || len(n.written()) != 0 {
		t.Fatalf("err = %v, writes %v", err, n.written())
	}
}

func TestFloatingRefusesATokenWithoutProject(t *testing.T) {
	f, n := newNeutron(t)
	inner := f.override
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "POST" && r.URL.Path == "/v3/auth/tokens" {
			w.Header().Set("X-Subject-Token", "tok")
			w.WriteHeader(201)
			fmt.Fprint(w, strings.Replace(f.token(), `"project":{"id":"p1","name":"demo"},`, "", 1))
			return true
		}
		return inner(w, r)
	}
	_, err := run(floatArgs("--confirm")...)
	if err == nil || !strings.Contains(err.Error(), "names no project") || len(n.written()) != 0 {
		t.Fatalf("err = %v, writes %v", err, n.written())
	}
}

// Plan/act race: the address chosen is moved, claimed or changed between the
// listing and the update; the verb refuses instead of moving it.
func TestFloatingRaceBetweenPlanAndAct(t *testing.T) {
	tests := []struct {
		name string
		race func(f map[string]any) // runs after the verb read the address just before updating
		want string
	}{
		{"assigned before the re-read", nil, "meanwhile"},
		{"assigned after the re-read: 412", func(f map[string]any) { f["port_id"] = "px"; f["revision_number"] = 2 }, "412"},
		{"changed after the re-read: 412", func(f map[string]any) { f["revision_number"] = 2 }, "412"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, n := newNeutron(t)
			n.fips = []map[string]any{fip("f-a", "203.0.113.9", "ext1", "")}
			inner := f.override
			f.override = func(w http.ResponseWriter, r *http.Request) bool {
				handled := inner(w, r)
				n.mu.Lock()
				defer n.mu.Unlock()
				switch {
				case tc.race == nil && r.Method == "GET" && r.URL.Path == "/network/v2.0/floatingips" && r.URL.Query().Get("floating_network_id") != "":
					n.find("f-a")["port_id"] = "p-of-another-server"
				case tc.race != nil && r.Method == "GET" && r.URL.Path == "/network/v2.0/floatingips/f-a":
					tc.race(n.find("f-a"))
				}
				return handled
			}
			out, err := run(floatArgs("--confirm")...)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(out, "floating IP: 203.0.113.9") || len(n.written()) != 0 {
				t.Fatalf("err = %v, writes %v\n%s", err, n.written(), out)
			}
		})
	}
}

func TestFloatingReuseSendsTheRevision(t *testing.T) {
	f, n := newNeutron(t)
	n.fips = []map[string]any{fip("f-a", "203.0.113.9", "ext1", "")}
	n.find("f-a")["revision_number"] = 7
	var match string
	inner := f.override
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "PUT" {
			match = r.Header.Get("If-Match")
		}
		return inner(w, r)
	}
	if out, err := run(floatArgs("--confirm")...); err != nil || match != "revision_number=7" {
		t.Fatalf("%v If-Match %q\n%s", err, match, out)
	}
}

func TestFloatingRefusesAnAddressOfAnotherProjectAtTheReread(t *testing.T) {
	f, n := newNeutron(t)
	n.fips = []map[string]any{fip("f-a", "203.0.113.9", "ext1", "")}
	inner := f.override
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		handled := inner(w, r)
		if r.Method == "GET" && r.URL.Path == "/network/v2.0/floatingips" && r.URL.Query().Get("floating_network_id") != "" {
			n.mu.Lock()
			n.find("f-a")["project_id"] = "someone-else"
			n.mu.Unlock()
		}
		return handled
	}
	_, err := run(floatArgs("--confirm")...)
	if err == nil || !strings.Contains(err.Error(), `belongs to project "someone-else"`) || len(n.written()) != 0 {
		t.Fatalf("err = %v, writes %v", err, n.written())
	}
}

// The success is only reported for the port asked: after the update and in the wait.
func TestFloatingVerifiesThePortOfTheAnswer(t *testing.T) {
	t.Run("update answers another port", func(t *testing.T) {
		f, n := newNeutron(t)
		n.fips = []map[string]any{fip("f-a", "203.0.113.9", "ext1", "")}
		inner := f.override
		f.override = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == "PUT" {
				n.reply(w, 200, map[string]any{"floatingip": fip("f-a", "203.0.113.9", "ext1", "px")})
				return true
			}
			return inner(w, r)
		}
		out, err := run(floatArgs("--confirm")...)
		if err == nil || !strings.Contains(err.Error(), `associated with port "px", not p1`) || strings.Contains(out, "floating IP: ") {
			t.Fatalf("err = %v\n%s", err, out)
		}
	})
	t.Run("wait sees another port", func(t *testing.T) {
		f, n := newNeutron(t)
		n.fips = []map[string]any{fip("f-a", "203.0.113.9", "ext1", "")}
		inner := f.override
		f.override = func(w http.ResponseWriter, r *http.Request) bool {
			handled := inner(w, r)
			if r.Method == "PUT" {
				n.mu.Lock()
				n.find("f-a")["port_id"] = "px"
				n.mu.Unlock()
			}
			return handled
		}
		out, err := run(floatArgs("--confirm")...)
		if err == nil || !strings.Contains(err.Error(), `associated with port "px", not p1`) || strings.Contains(out, "floating IP: ") {
			t.Fatalf("err = %v\n%s", err, out)
		}
	})
}

// Release has the plan/act race too: the address moved to another server's
// port after the listing is refused, nothing written.
func TestFloatingReleaseRefusesAnAddressMovedAfterTheListing(t *testing.T) {
	f, n := newNeutron(t)
	n.fips = []map[string]any{fip("f1", "203.0.113.5", "ext1", "p1")}
	inner := f.override
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		handled := inner(w, r)
		if r.Method == "GET" && r.URL.Path == "/network/v2.0/floatingips" && r.URL.Query().Get("port_id") == "p1" {
			n.mu.Lock()
			n.find("f1")["port_id"] = "p-of-another-server"
			n.find("f1")["revision_number"] = 2
			n.mu.Unlock()
		}
		return handled
	}
	out, err := run(releaseArgs("--delete", "--confirm")...)
	if err == nil || !strings.Contains(err.Error(), `now associated with port "p-of-another-server"`) || len(n.written()) != 0 || strings.Contains(out, "released") {
		t.Fatalf("err = %v, writes %v\n%s", err, n.written(), out)
	}
}

// Between our disassociate and our delete another run takes the freed address:
// the delete is refused (re-read), and a change after that re-read is a 412.
func TestFloatingReleaseDeleteRefusesAConcurrentReuse(t *testing.T) {
	tests := []struct {
		name      string
		afterRead bool                   // true: runs on the delete's re-read (2nd GET), false: on the disassociation
		take      func(f map[string]any) // the other run's change
		want      string
	}{
		{"taken before the re-read", false, func(f map[string]any) { f["port_id"] = "p-of-another-server"; f["revision_number"] = 9 }, "meanwhile"},
		{"taken after the re-read", true, func(f map[string]any) { f["revision_number"] = 9 }, "412"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, n := newNeutron(t)
			n.fips = []map[string]any{fip("f1", "203.0.113.5", "ext1", "p1")}
			inner := f.override
			gets := 0
			f.override = func(w http.ResponseWriter, r *http.Request) bool {
				handled := inner(w, r)
				if r.Method == "GET" && r.URL.Path == "/network/v2.0/floatingips/f1" {
					gets++
				}
				if (!tc.afterRead && r.Method == "PUT") || (tc.afterRead && r.Method == "GET" && r.URL.Path == "/network/v2.0/floatingips/f1" && gets == 2) {
					n.mu.Lock()
					tc.take(n.find("f1"))
					n.mu.Unlock()
				}
				return handled
			}
			out, err := run(releaseArgs("--delete", "--confirm")...)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(strings.Join(n.written(), "|"), "DELETE") || strings.Contains(out, "deleted") {
				t.Fatalf("err = %v, writes %v\n%s", err, n.written(), out)
			}
		})
	}
}

// The release carries the revision it read on the disassociation and on the delete.
func TestFloatingReleaseSendsTheRevision(t *testing.T) {
	f, n := newNeutron(t)
	n.fips = []map[string]any{fip("f1", "203.0.113.5", "ext1", "p1")}
	n.find("f1")["revision_number"] = 7
	var seen []string
	inner := f.override
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "PUT" || r.Method == "DELETE" {
			seen = append(seen, r.Method+" "+r.Header.Get("If-Match"))
		}
		return inner(w, r)
	}
	if out, err := run(releaseArgs("--delete", "--confirm")...); err != nil || strings.Join(seen, "|") != "PUT revision_number=7|DELETE revision_number=8" {
		t.Fatalf("%v %v\n%s", err, seen, out)
	}
}

// A release of an address of another project is refused at the re-read.
func TestFloatingReleaseRefusesAnotherProjectsAddress(t *testing.T) {
	f, n := newNeutron(t)
	n.fips = []map[string]any{fip("f1", "203.0.113.5", "ext1", "p1")}
	inner := f.override
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		handled := inner(w, r)
		if r.Method == "GET" && r.URL.Path == "/network/v2.0/floatingips" && r.URL.Query().Get("port_id") == "p1" {
			n.mu.Lock()
			n.find("f1")["project_id"] = "someone-else"
			n.mu.Unlock()
		}
		return handled
	}
	_, err := run(releaseArgs("--confirm")...)
	if err == nil || !strings.Contains(err.Error(), `belongs to project "someone-else"`) || len(n.written()) != 0 {
		t.Fatalf("err = %v, writes %v", err, n.written())
	}
}

// A port mismatch seen while waiting is final: one re-read and one look, no retries.
func TestFloatingWaitDoesNotRetryAPortMismatch(t *testing.T) {
	f, n := newNeutron(t)
	n.fips = []map[string]any{fip("f-a", "203.0.113.9", "ext1", "")}
	inner := f.override
	gets := 0
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		handled := inner(w, r)
		if r.Method == "PUT" {
			n.mu.Lock()
			n.find("f-a")["port_id"] = "px"
			n.mu.Unlock()
		}
		if r.Method == "GET" && r.URL.Path == "/network/v2.0/floatingips/f-a" {
			gets++
		}
		return handled
	}
	_, err := run(floatArgs("--confirm")...)
	if err == nil || !strings.Contains(err.Error(), "id=f-a") || gets != 2 {
		t.Fatalf("err = %v, GETs of the address = %d, want 2 (re-read + one look)", err, gets)
	}
}

// When the allocation cannot be verified the error names the address to clean up.
func TestFloatingUnverifiedAllocationNamesTheAddress(t *testing.T) {
	f, n := newNeutron(t)
	inner := f.override
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "POST" && r.URL.Path == "/network/v2.0/floatingips" {
			n.mu.Lock()
			n.nextID++
			id := fmt.Sprintf("new%d", n.nextID)
			n.fips = append(n.fips, fip(id, "203.0.113.99", "ext1", "px"))
			n.mu.Unlock()
			n.reply(w, 201, map[string]any{"floatingip": fip(id, "203.0.113.99", "ext1", "px")})
			return true
		}
		return inner(w, r)
	}
	_, err := run(floatArgs("--confirm")...)
	if err == nil || !strings.Contains(err.Error(), "id=new1") || !strings.Contains(err.Error(), "still allocated") {
		t.Fatalf("err = %v", err)
	}
}

// The wait failing leaves the address as it is, and says which one.
func TestFloatingWaitFailureNamesTheAddress(t *testing.T) {
	f, n := newNeutron(t)
	_ = f
	n.failFrom["GET /network/v2.0/floatingips/new1"] = 1
	_, err := run(floatArgs("--confirm")...)
	if err == nil || !strings.Contains(err.Error(), "floating IP id=new1 was left as it is") {
		t.Fatalf("err = %v", err)
	}
}

// L3-HA routers own their interfaces as network:ha_router_replicated_interface.
func TestFloatingHARouterInterface(t *testing.T) {
	_, n := newNeutron(t)
	n.ports[1]["device_owner"] = "network:ha_router_replicated_interface"
	out, err := run(floatArgs()...)
	if err != nil || !strings.Contains(out, "allocate a floating IP from network ext1") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// Text from the API is printed escaped, never acted on by a terminal.
func TestFloatingEscapesAPIText(t *testing.T) {
	_, n := newNeutron(t)
	n.fips = []map[string]any{fip("f1", "203.0.113.5\x1b[2J", "ext1", "p1")}
	out, err := run(releaseArgs()...)
	if err != nil || strings.Contains(out, "\x1b") || !strings.Contains(out, `203.0.113.5\u001b[2J`) {
		t.Fatalf("%v\n%q", err, out)
	}
	_, err = run(floatArgs()...)
	if err == nil || strings.Contains(err.Error(), "\x1b") || !strings.Contains(err.Error(), `\u001b`) {
		t.Fatalf("err = %q", err)
	}
}
