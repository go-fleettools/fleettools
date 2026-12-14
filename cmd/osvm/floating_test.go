package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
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
	return map[string]any{"id": id, "floating_ip_address": addr, "floating_network_id": net, "port_id": portID, "status": "DOWN"}
}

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
				(q.Get("device_owner") == "" || p["device_owner"] == q.Get("device_owner")) {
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
				(q.Get("floating_network_id") == "" || f["floating_network_id"] == q.Get("floating_network_id")) {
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
			target := "<null>"
			f["port_id"] = ""
			if p := in.F["port_id"]; p != nil {
				target, f["port_id"] = *p, *p
			}
			n.writes = append(n.writes, fmt.Sprintf("PUT %s port=%s", r.URL.Path, target))
			n.reply(w, 200, map[string]any{"floatingip": f})
		case "DELETE":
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
	return append([]string{cloudArg, "floating", "--server-id=s1", "--server-name=vm"}, extra...)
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
		{"no cloud", nil, []string{"floating", "--server-id=s1", "--server-name=vm"}, "--cloud is required"},
		{"no id", nil, []string{cloudArg, "floating", "--server-name=vm"}, "--server-id and --server-name are required"},
		{"no name", nil, []string{cloudArg, "floating", "--server-id=s1"}, "--server-id and --server-name are required"},
		{"wildcard id", nil, []string{cloudArg, "floating", "--server-id=s*", "--server-name=vm"}, "no wildcard"},
		{"wildcard name", nil, []string{cloudArg, "floating", "--server-id=s1", "--server-name=*"}, "no wildcard"},
		{"delete without release", nil, floatArgs("--delete"), "--delete only goes with --release"},
		{"bad timeout", nil, floatArgs("--timeout=0s"), "--timeout must be positive"},
		{"unknown id", nil, []string{cloudArg, "floating", "--server-id=nope", "--server-name=vm"}, `no server has id "nope"`},
		{"name mismatch", nil, []string{cloudArg, "floating", "--server-id=s1", "--server-name=other"}, `is named "vm", not "other"`},
		{"no port", func(n *neutron, _ *fakeCloud) { n.ports = nil }, floatArgs(), "has 0 ports, exactly one is required"},
		{"two ports", func(n *neutron, _ *fakeCloud) { n.ports = append(n.ports, port("p2", "s1", "compute:nova", "sub2")) }, floatArgs(), "has 2 ports, exactly one is required"},
		{"already has one", func(n *neutron, _ *fakeCloud) { n.fips = []map[string]any{fip("f1", "203.0.113.5", "ext1", "p1")} }, floatArgs(), "already has floating IP 203.0.113.5"},
		{"no router", func(n *neutron, _ *fakeCloud) { n.ports = n.ports[:1] }, floatArgs(), "no router with an external gateway"},
		{"router without gateway", func(n *neutron, _ *fakeCloud) { n.routers["r1"] = "" }, floatArgs(), "no router with an external gateway"},
		{"two external networks", func(n *neutron, _ *fakeCloud) {
			n.ports = append(n.ports, port("ri2", "r2", "network:router_interface", "sub1"))
			n.routers["r2"] = "ext2"
		}, floatArgs(), "reaches several external networks (ext1, ext2)"},
		{"release without one", nil, floatArgs("--release"), "has no floating IP: nothing to release"},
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
	out, err := run(floatArgs("--release")...)
	if err != nil || !strings.Contains(out, "plan: disassociate floating IP 203.0.113.5 id=f1 from server vm id=s1") ||
		strings.Contains(out, "plan: delete") || !strings.Contains(out, "dry run: nothing changed") || len(n.written()) != 0 {
		t.Fatalf("dry run: %v\n%s %v", err, out, n.written())
	}
	out, err = run(floatArgs("--release", "--confirm")...)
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
	out, err := run(floatArgs("--release", "--delete")...)
	if err != nil || !strings.Contains(out, "plan: delete floating IP 203.0.113.5 id=f1") || len(n.written()) != 0 {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	out, err = run(floatArgs("--release", "--delete", "--confirm")...)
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
		{"wait read", nil, "GET /network/v2.0/floatingips/new1", -1, floatArgs("--confirm"), "floating IP 203.0.113.99: "},
		{"release", func(n *neutron) { n.fips = []map[string]any{fip("f1", "203.0.113.5", "ext1", "p1")} }, "PUT /network/v2.0/floatingips/f1", 1, floatArgs("--release", "--confirm"), "disassociate floating IP 203.0.113.5"},
		{"release delete", func(n *neutron) { n.fips = []map[string]any{fip("f1", "203.0.113.5", "ext1", "p1")} }, "DELETE /network/v2.0/floatingips/f1", 1, floatArgs("--release", "--delete", "--confirm"), "delete floating IP 203.0.113.5"},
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
