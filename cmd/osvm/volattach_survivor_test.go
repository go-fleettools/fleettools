package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumes"
	"github.com/gophercloud/gophercloud/v2/pagination"
)

func isVolumeCreate(r *http.Request) bool {
	return r.Method == "POST" && r.URL.Path == "/volume/v3/p1/volumes"
}

// Cinder answering for another name or size than asked is refused, and the
// answer is never attached.
func TestVolumeAttachRefusesACreateAnswerThatIsNotTheRequest(t *testing.T) {
	for _, body := range []string{
		`{"volume":{"id":"vol1","name":"other","size":200,"status":"creating"}}`,
		`{"volume":{"id":"vol1","name":"data-4","size":1,"status":"creating"}}`,
	} {
		v := newVAFake(t)
		v.answer(202, body, isVolumeCreate)
		_, err := run(vaSecArgs...)
		if err == nil || !strings.Contains(err.Error(), "refusing to attach it") {
			t.Fatalf("body %s: err=%v", body, err)
		}
		if v.isAttached() {
			t.Errorf("body %s: attached", body)
		}
	}
}

// An existing volume whose id is not a plain id is refused before any use.
func TestVolumeAttachRefusesAnExistingVolumeWithABadID(t *testing.T) {
	v := newVAFake(t)
	v.answer(200, `{"volumes":[{"id":"a/b","name":"data-4","size":200,"status":"available","attachments":[]}]}`,
		func(r *http.Request) bool {
			return r.Method == "GET" && (r.URL.Path == "/volume/v3/p1/volumes/detail" || r.URL.Path == "/volume/v3/p1/volumes")
		})
	seen := v.paths()
	_, err := run(vaSecArgs...)
	if err == nil || !strings.Contains(err.Error(), "is not an id") {
		t.Fatalf("err=%v", err)
	}
	if len(v.mutations()) != 0 {
		t.Errorf("sent %v", v.mutations())
	}
	for _, p := range seen() {
		if strings.Contains(p, "a/b") {
			t.Errorf("request to %s", p)
		}
	}
}

// An extraction error ends the listing; it is not swallowed as an empty page.
func TestCollectCappedReturnsTheExtractError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"volumes":[{"id":"a"}]}`)
	}))
	defer srv.Close()
	sc := &gophercloud.ServiceClient{ProviderClient: &gophercloud.ProviderClient{}, Endpoint: srv.URL + "/"}
	boom := errors.New("boom")
	got, err := collectCapped(context.Background(), volumes.List(sc, nil),
		func(pagination.Page) ([]string, error) { return []string{"x"}, boom })
	if !errors.Is(err, boom) {
		t.Fatalf("err=%v", err)
	}
	if len(got) != 0 {
		t.Errorf("items kept after the error: %v", got)
	}
}

// Plain text goes through cleanText without a copy.
func TestCleanTextPlainTextDoesNotAllocate(t *testing.T) {
	s := "plain text"
	if n := testing.AllocsPerRun(100, func() { _ = cleanText(s) }); n != 0 {
		t.Errorf("cleanText of plain text allocated %v times", n)
	}
	if got := cleanText("a\x1b[2Jb"); got != `a\u001b[2Jb` {
		t.Errorf("got %q", got)
	}
}
