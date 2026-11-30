package main

import (
	"net/http/httptest"
	"reflect"
	"testing"

	"golang.org/x/mod/module"
)

// An unusable configuration still yields a non-nil target (an error beside it).
func TestNewTargetNeverNil(t *testing.T) {
	tg, err := newTarget(config{})
	if err == nil || tg == nil || tg.ctx == nil {
		t.Fatalf("target %v err %v", tg, err)
	}
}

func TestChinaMirrorNameIsAnExplicitURL(t *testing.T) {
	tg, err := parseTarget(config{sumdb: "sum.golang.google.cn", proxy: "https://p.example"})
	if err != nil || tg.name != "sum.golang.org" || tg.explicit != "https://sum.golang.google.cn" {
		t.Fatalf("%+v %v", tg, err)
	}
}

func TestVerifierKeyIsReducedToItsName(t *testing.T) {
	tg, err := parseTarget(config{sumdb: "sum.golang.org+033de0ae+Ac4zctda0e5eza+HJyk9SxEdh+s3Ux18htTTAD8OuAn8", proxy: "direct"})
	if err != nil || tg.name != "sum.golang.org" || tg.direct != "https://sum.golang.org" {
		t.Fatalf("%+v %v", tg, err)
	}
}

func TestSplitProxiesSkipsEmptyEntries(t *testing.T) {
	got := splitProxies("https://a.example/,, |https://b.example,")
	want := []proxyEntry{{url: "https://a.example", fallback: false}, {url: "https://b.example", fallback: false}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
}

// Only a line of exactly three fields, for this path, with an h1: hash counts.
func TestCheckRecordIgnoresMalformedLines(t *testing.T) {
	m := module.Version{Path: "example.com/Mod", Version: "v1.0.0"}
	tree := "\n\ngo.sum database tree\n1\nxx=\n\n— sum.golang.org sig\n"
	for name, lines := range map[string]string{
		"four fields": "example.com/Mod v1.0.0 h1:a= extra\nexample.com/Mod v1.0.0/go.mod h1:b= extra",
		"other path":  "example.com/Other v1.0.0 h1:a=\nexample.com/Other v1.0.0/go.mod h1:b=",
		"other hash":  "example.com/Mod v1.0.0 h2:a=\nexample.com/Mod v1.0.0/go.mod h2:b=",
	} {
		if err := checkRecord(m, []byte("1\n"+lines+tree)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := checkRecord(m, []byte(record)); err != nil {
		t.Fatalf("%v", err)
	}
}

// A module already indexed is not asked about again while another waits.
func TestIndexedModuleIsNotAskedAgain(t *testing.T) {
	d := &db{statuses: []int{200, 404}, body: record}
	srv := httptest.NewServer(d)
	defer srv.Close()
	rig(t, direct(srv))
	// Round 1: the first module is indexed (call 0), the second is 404 (call
	// 1). Round 2 asks about the second only (call 2), then the run ends.
	code, out, _ := drive("--deadline", "20s", "--interval", "15s", mod+"@v1.0.0", "example.com/Mod2@v1.0.0")
	if d.calls != 3 || code != 1 {
		t.Fatalf("calls %d paths %q code %d out %q", d.calls, d.paths, code, out)
	}
}
