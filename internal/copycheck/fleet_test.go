package copycheck

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const dupA = `package a

import "fmt"

func Mix(state []uint32, input []byte, rounds int) ([]uint32, error) {
	if len(input) == 0 {
		return nil, fmt.Errorf("empty")
	}
	acc := uint32(0)
	for i := 0; i < rounds; i++ {
		word := uint32(input[i%len(input)])
		acc = acc<<5 | acc>>27
		acc ^= word * 31
		state[i%len(state)] += acc
		if acc&1 == 1 {
			state[(i+1)%len(state)] ^= word << 8
		} else {
			state[(i+3)%len(state)] -= word >> 2
		}
		switch i % 4 {
		case 0:
			acc += state[0] * 7
		case 1:
			acc -= state[1] / 3
		case 2:
			acc ^= state[2] % 11
		default:
			acc |= state[3] & 0x0f
		}
	}
	for j := len(state) - 1; j > 0; j-- {
		state[j] ^= state[j-1] >> 13
		state[j] += state[j-1] << 7
		if state[j] == 0 {
			state[j] = acc + uint32(j)
		}
	}
	out := make([]uint32, len(state))
	copy(out, state)
	return out, nil
}
`

// dupB is dupA with every name we choose replaced.
var dupB = strings.NewReplacer("package a", "package b", "Mix", "Stir", "state", "pool", "input", "feed",
	"rounds", "turns", "acc", "sum", "word", "w", "out", "res").Replace(dupA)

const otherGo = `package c

func Walk(tree map[string][]string, root string) []string {
	seen := map[string]bool{}
	var order []string
	var visit func(string)
	visit = func(n string) {
		if seen[n] {
			return
		}
		seen[n] = true
		for _, child := range tree[n] {
			visit(child)
		}
		order = append(order, n)
	}
	visit(root)
	return order
}
`

func mkRepo(t testing.TB, name string, files map[string]string) FleetRepo {
	t.Helper()
	dir := t.TempDir()
	for p, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return FleetRepo{Name: name, Dir: dir}
}

func compare(t testing.TB, repos ...FleetRepo) *FleetReport {
	t.Helper()
	o := DefaultFleetOptions()
	o.Repos = repos
	rep, err := CompareFleet(o)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

// The positive control: it fails if the comparison is deleted.
func TestFleetFindsRenamedDuplicate(t *testing.T) {
	rep := compare(t, mkRepo(t, "a", map[string]string{"mix.go": dupA}), mkRepo(t, "b", map[string]string{"sub/stir.go": dupB}))
	if len(rep.Copies) != 1 {
		t.Fatalf("copies: %+v", rep.Copies)
	}
	b := rep.Copies[0]
	if b.Kind != "code" || b.Test || b.Tokens < 100 || len(b.Locations) != 2 ||
		b.Locations[0].Repo != "a" || b.Locations[0].File != "mix.go" || b.Locations[1].File != "sub/stir.go" {
		t.Fatalf("block: %+v", b)
	}
}

func TestFleetUnrelatedAndSameRepo(t *testing.T) {
	// The same text twice in ONE repository is not a fleet finding.
	rep := compare(t, mkRepo(t, "a", map[string]string{"mix.go": dupA, "two/mix.go": dupB}), mkRepo(t, "c", map[string]string{"walk.go": otherGo}))
	if len(rep.Copies) != 0 || len(rep.Candidates) != 0 {
		t.Fatalf("found %+v %+v", rep.Copies, rep.Candidates)
	}
}

func TestFleetThreeReposOneBlockAndTests(t *testing.T) {
	rep := compare(t,
		mkRepo(t, "a", map[string]string{"mix.go": dupA}),
		mkRepo(t, "b", map[string]string{"mix.go": dupB}),
		mkRepo(t, "c", map[string]string{"mix.go": dupA, "walk.go": otherGo}))
	if len(rep.Copies) != 1 || len(rep.Copies[0].Locations) != 3 {
		t.Fatalf("copies: %+v", rep.Copies)
	}
	rep = compare(t,
		mkRepo(t, "a", map[string]string{"mix.go": dupA}),
		mkRepo(t, "b", map[string]string{"mix_test.go": dupB, "w.go": otherGo}))
	if len(rep.Copies) != 1 || !rep.Copies[0].Test || rep.Read[1].TestFiles != 1 {
		t.Fatalf("test copy: %+v %+v", rep.Copies, rep.Read)
	}
}

func TestFleetTableAndShadows(t *testing.T) {
	nums := "var sbox = []byte{99, 124, 119, 123, 242, 107, 111, 197, 48, 1, 103, 43, 254, 215, 171, 118, 202, 130, 201, 125}\n"
	a := mkRepo(t, "a", map[string]string{"t.go": "package a\n" + nums})
	b := mkRepo(t, "b", map[string]string{"t.go": "package b\n" + nums})
	rep := compare(t, a, b)
	if len(rep.Copies) != 1 || rep.Copies[0].Kind != "table" || rep.Copies[0].Numbers != 20 {
		t.Fatalf("copies: %+v", rep.Copies)
	}
	if len(rep.Candidates) != 1 || rep.Candidates[0].Anchors[0].Kind != "table" {
		t.Fatalf("candidates: %+v", rep.Candidates)
	}
	// Two reference trees are never compared with each other.
	s1, s2 := mkRepo(t, "s1", map[string]string{"mix.go": dupA}), mkRepo(t, "s2", map[string]string{"mix.go": dupB, "bad.go": "not go"})
	s1.Shadow, s2.Shadow = true, true
	rep = compare(t, mkRepo(t, "c", map[string]string{"w.go": otherGo}), s1, s2)
	// A reference file that does not parse is said, not ignored.
	if len(rep.Copies) != 0 || len(rep.Candidates) != 0 || len(rep.Unread) != 1 || rep.Unread[0].Repo != "s2" {
		t.Fatalf("shadow/shadow: %+v", rep)
	}
}

// Same RFC, different code: one capability twice.
const derOne = `// Package one writes CMS structures, RFC 5652 §5.
package one

var oidSigned = []byte{0x06, 0x09, 0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x07, 0x02}

func derLength(n int) []byte {
	if n < 128 {
		return []byte{byte(n)}
	}
	var b []byte
	for ; n > 0; n >>= 8 {
		b = append([]byte{byte(n)}, b...)
	}
	return append([]byte{0x80 | byte(len(b))}, b...)
}
`

const derTwo = `package two

import "encoding/asn1"

// SignedData is the type of RFC 5652.
var SignedData = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 2}

func encodeDERLength(size uint) (out []byte) {
	switch {
	case size < 0x80:
		out = append(out, byte(size))
	default:
		var tmp [8]byte
		i := len(tmp)
		for size != 0 {
			i--
			tmp[i], size = byte(size), size/256
		}
		out = append(append(out, byte(0x80+len(tmp)-i)), tmp[i:]...)
	}
	return
}
`

func TestFleetFunctionalCluster(t *testing.T) {
	rep := compare(t, mkRepo(t, "one", map[string]string{"one.go": derOne}), mkRepo(t, "two", map[string]string{"x/two.go": derTwo}))
	if len(rep.Copies) != 0 {
		t.Fatalf("not a copy: %+v", rep.Copies)
	}
	if len(rep.Candidates) != 1 {
		t.Fatalf("candidates: %+v", rep.Candidates)
	}
	c := rep.Candidates[0]
	want := []Anchor{{"algorithm", "der/asn1-encoding"}, {"oid", "1.2.840.113549.1.7.2"}, {"spec", "RFC 5652"}}
	if !reflect.DeepEqual(c.Anchors, want) || c.Score != 6 || c.Members[1].Package != "x" || len(c.Members[0].Evidence) == 0 {
		t.Fatalf("cluster: %+v", c)
	}
	if !strings.Contains(rep.Note, "CANDIDATES") {
		t.Fatal("the report must say that a cluster is not a verdict")
	}
}

func TestFleetShadowAPI(t *testing.T) {
	std := mkRepo(t, "std:x", map[string]string{"p.go": "package pbkdf2\n\nfunc Key(password, salt []byte, iter, n int) []byte { return nil }\n"})
	std.Shadow = true
	ours := mkRepo(t, "ours", map[string]string{"k.go": "package kdf\n\nfunc Key(pw, s []byte, rounds, size int) []byte { return pw }\n"})
	rep := compare(t, ours, std)
	if len(rep.Candidates) != 1 || rep.Candidates[0].Anchors[0].Kind != "shadow" {
		t.Fatalf("candidates: %+v", rep.Candidates)
	}
}

func TestFleetSpreadIsBoilerplate(t *testing.T) {
	o := DefaultFleetOptions()
	o.MaxSpread = 2
	for _, n := range []string{"a", "b", "c"} {
		o.Repos = append(o.Repos, mkRepo(t, n, map[string]string{"m.go": dupA, "d.go": derOne}))
	}
	rep, err := CompareFleet(o)
	// The copy stays; the anchors make no cluster, and each is listed.
	if err != nil || len(rep.Copies) != 1 || len(rep.Candidates) != 0 || len(rep.Omitted) != 4 {
		t.Fatalf("%v %+v", err, rep)
	}
}

func TestFleetSkipsWhatIsNotOurs(t *testing.T) {
	rep := compare(t,
		mkRepo(t, "a", map[string]string{"mix.go": dupA}),
		mkRepo(t, "b", map[string]string{
			"w.go":              otherGo,
			"vendor/v.go":       dupB,
			"testdata/t.go":     dupB,
			".hidden/h.go":      dupB,
			"node_modules/n.go": dupB,
			"gen.go":            "// Code generated by x. DO NOT EDIT.\r\n\n" + dupB,
			"README.md":         "text",
		}))
	// README.md and the directories are not source, and not unread either.
	if len(rep.Unread) != 0 || len(rep.Read) != 2 {
		t.Fatalf("unread %+v, read %+v", rep.Unread, rep.Read)
	}
	if len(rep.Copies) != 0 || rep.Read[1].Files != 1 || rep.Read[1].Generated != 1 {
		t.Fatalf("%+v %+v", rep.Copies, rep.Read)
	}
}

func TestFleetUnreadIsNeverSilent(t *testing.T) {
	a := mkRepo(t, "a", map[string]string{"mix.go": dupA})
	file := filepath.Join(a.Dir, "mix.go")
	for name, bad := range map[string]FleetRepo{
		"missing":     {Name: "x", Dir: filepath.Join(a.Dir, "nope")},
		"a file":      {Name: "x", Dir: file},
		"empty":       mkRepo(t, "x", nil),
		"only tests":  mkRepo(t, "x", map[string]string{"a_test.go": dupA}),
		"unparseable": mkRepo(t, "x", map[string]string{"a.go": "package x\nfunc {"}),
	} {
		rep := compare(t, a, bad)
		if len(rep.Unread) != 1 || rep.Unread[0].Repo != "x" || rep.Unread[0].Reason == "" || len(rep.Read) != 1 {
			t.Errorf("%s: %+v", name, rep)
		}
	}
}

func TestFleetBounds(t *testing.T) {
	a := mkRepo(t, "a", map[string]string{"mix.go": dupA})
	b := mkRepo(t, "b", map[string]string{"mix.go": dupA, "w.go": otherGo})
	// Each limit is told apart by what it says: another refusal in the same
	// run must not answer for it.
	for _, c := range []struct {
		want string
		set  func(*FleetLimits)
	}{
		{"over 1 Go files", func(l *FleetLimits) { l.Files = 1 }},
		{"limit", func(l *FleetLimits) { l.FileBytes = int64(len(dupA)) - 1 }},
		{"bytes of Go source", func(l *FleetLimits) { l.RepoBytes = int64(len(dupA)) }},
	} {
		o := DefaultFleetOptions()
		c.set(&o.Limits)
		o.Repos = []FleetRepo{a, b}
		rep, err := CompareFleet(o)
		if err != nil || len(rep.Unread) == 0 || !strings.Contains(rep.Unread[len(rep.Unread)-1].Reason, c.want) {
			t.Errorf("%s: %v %+v", c.want, err, rep)
		}
	}
}

func TestFleetOptionsRefused(t *testing.T) {
	two := []FleetRepo{{Name: "a"}, {Name: "b"}}
	for i, f := range []func(*FleetOptions){
		func(o *FleetOptions) { o.ShapeK = 1 },
		func(o *FleetOptions) { o.ShapeW = 0 },
		func(o *FleetOptions) { o.MinTokens = 3 },
		func(o *FleetOptions) { o.MinSim = 0 },
		func(o *FleetOptions) { o.MinSim = 2 },
		func(o *FleetOptions) { o.MaxSpread = 1 },
		func(o *FleetOptions) { o.Repos = two[:1] },
		func(o *FleetOptions) { o.Repos = []FleetRepo{{Name: "a"}, {Name: "a"}} },
		func(o *FleetOptions) { o.Repos = []FleetRepo{{Name: ""}, {Name: "a"}} },
		func(o *FleetOptions) { o.Repos = []FleetRepo{{Name: "a", Shadow: true}, {Name: "b", Shadow: true}} },
	} {
		o := DefaultFleetOptions()
		o.Repos = two
		f(&o)
		if _, err := CompareFleet(o); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
}

func TestFleetDeterministic(t *testing.T) {
	repos := []FleetRepo{
		mkRepo(t, "a", map[string]string{"mix.go": dupA, "d.go": derOne, "w.go": otherGo}),
		mkRepo(t, "b", map[string]string{"mix.go": dupB, "d.go": derTwo}),
		mkRepo(t, "c", map[string]string{"x/mix.go": dupA, "y/mix.go": dupB, "d.go": derOne}),
	}
	first, _ := json.Marshal(compare(t, repos...))
	for range 8 {
		next, _ := json.Marshal(compare(t, repos...))
		if string(next) != string(first) {
			t.Fatalf("differs:\n%s\n%s", first, next)
		}
	}
}

func TestAnchorReaders(t *testing.T) {
	got := specAnchors("RFC-8018, ISO/IEC 9797-1, FIPS PUB 180-4, NIST SP 800-38A, ITU X.690")
	want := []string{"RFC 8018", "ISO 9797-1", "FIPS 180-4", "NIST SP 800-38A", "ITU X.690"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("specs: %q", got)
	}
	if got := oidAnchors("v1.2.3 10.0.0.1 2.16.840.1.101"); !reflect.DeepEqual(got, []string{"2.16.840.1.101"}) {
		t.Fatalf("oids: %q", got)
	}
	for _, c := range []struct {
		in   []byte
		want string
	}{
		{[]byte{0x55, 0x1d, 0x0f, 0x01}, "2.5.29.15.1"},
		{[]byte{0x2a, 0x86, 0x48}, ""},
		{[]byte{0x01, 0x02, 0x03}, ""},
		{[]byte{0x2a, 0x86, 0x88}, ""},
		{[]byte{0x2b, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01}, ""},
	} {
		if got, ok := derOID(c.in); got != c.want || ok != (c.want != "") {
			t.Errorf("derOID(%x) = %q %v", c.in, got, ok)
		}
	}
	for v, want := range map[uint64]bool{
		0x04034b50: true, 0xedb88320: true, 0x67452301: true, 0x9e3779b97f4a7c15: true,
		100: false, 0xffffffff: false, 0x7fffffff: false, 0x01000000: false, 0x55555555: false,
		0xfffffffe: false, 1<<63 - 1: false,
	} {
		if isMagic(v) != want {
			t.Errorf("isMagic(%#x) = %v", v, !want)
		}
	}
}

func FuzzFacts(f *testing.F) {
	f.Add([]byte(derOne))
	f.Add([]byte(derTwo))
	f.Add([]byte("package p\nvar x = []byte{0x2a, 0x86, 0x48, 0x01}\nvar y = asn1.ObjectIdentifier{a}\n"))
	f.Fuzz(func(t *testing.T, src []byte) {
		if len(src) > 1<<16 {
			return
		}
		p := &pkgFacts{seen: map[Anchor]DupLocation{}}
		_ = p.facts("f.go", src)
		_, _ = derOID(src)
		_ = fleetShape("0", src, 17, 6)
	})
}
