package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gophercloud/gophercloud/v2"
	tokens2 "github.com/gophercloud/gophercloud/v2/openstack/identity/v2/tokens"
)

func TestQuietMessage(t *testing.T) {
	status := func(url string) string {
		return gophercloud.ErrUnexpectedResponseCode{Method: "GET", URL: url, Expected: []int{200}, Actual: 500, Body: []byte("boom")}.Error()
	}
	reauth := &gophercloud.ErrUnableToReauthenticate{}
	reauth.ErrOriginal = gophercloud.ErrUnexpectedResponseCode{Method: "GET", URL: "/v2/images?marker=sekrit", Expected: []int{200}, Actual: 401}
	reauth.ErrReauth = context.Canceled

	_, spaced := http.NewRequest("GET", "http://h/v2/images?marker=sek rit\"more\x7f", nil)
	_, relative := http.NewRequest("GET", "/v2/images?marker=sekrit\x7f", nil)
	for name, in := range map[string]string{
		"unparsable":          spaced.Error(),
		"unparsable relative": relative.Error(),
		"status":              status("http://h/v2/images?marker=sek]rit"),
		"status relative":     status("/v2/images?marker=sekrit"),
		"wrapped status":      reauth.Error(),
		"plain URL":           "cannot reach HTTPS://h/v2/images?marker=sekrit: refused",
		"quoted":              "cannot read: Get \"HTTP://h/v2/images?marker=sek ]\\\"rit\": refused",
		"bracket in query":    "http://h/v2/images?marker=sek]rit answered 404",
		"blank in query":      "http://h/v2/images?marker=sek rit answered 404",
		"IPv6 host":           "http://[::1]/v2/images?marker=sekrit answered 404",
	} {
		got := quietMessage(in)
		if strings.Contains(got, "sek") || strings.Contains(got, "rit") || strings.Contains(got, "more") {
			t.Errorf("%s: query kept: %s", name, got)
		}
		if !strings.Contains(got, "/v2/images") {
			t.Errorf("%s: path lost: %s", name, got)
		}
	}
	const plain = `flavor "what?" not found`
	if got := quietMessage(plain); got != plain {
		t.Errorf("a message without a URL changed: %s", got)
	}
}

func TestStatusErrorLosesItsQuery(t *testing.T) {
	in := gophercloud.ErrUnexpectedResponseCode{Method: "GET", URL: "http://h/v2/images?marker=sekrit", Expected: []int{200}, Actual: 404}
	got := quietRetry(context.Background(), "GET", in.URL, nil, in, 1)
	if strings.Contains(got.Error(), "sekrit") || !strings.Contains(got.Error(), "http://h/v2/images]") {
		t.Errorf("got %v", got)
	}
	if !gophercloud.ResponseCodeIs(got, 404) {
		t.Errorf("the status is no longer readable: %v", got)
	}
}

func TestStatusOfAPlainRequestLosesItsQuery(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	_, err := get(context.Background(), "http://"+host+"/sums?sig=sek]rit")
	if err == nil || quietMessage(err.Error()) != "http://"+host+"/sums answered 404" {
		t.Errorf("got %v", err)
	}
}

func TestCatalogURLWithoutAnOriginIsSkipped(t *testing.T) {
	var result tokens2.CreateResult
	result.Body = map[string]any{"access": map[string]any{"serviceCatalog": []any{map[string]any{
		"type": "compute", "name": "nova",
		"endpoints": []any{map[string]any{"publicURL": "http://h/v2", "internalURL": "", "adminURL": "http://h/%zz"}},
	}}}}
	g := &originGuard{}
	g.learn(result)
	if len(g.endpoints) != 1 || g.endpoints[0].Host != "h" {
		t.Errorf("endpoints: %v", g.endpoints)
	}
}
