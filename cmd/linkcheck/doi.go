package main

// doi.org links are decided by the DOI proxy REST API, not by following the
// redirect: the redirect ends on the publisher's page, and link.springer.com
// answered 503 to GitHub runners while doi.org answered 302 (go-mlkit/docs#6,
// go-symbolic/docs#7). Response codes and encoding rules:
// https://www.doi.org/factsheets/DOIProxy.html

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// maxDOIBody bounds a proxy API answer. A record is a few kilobytes.
const maxDOIBody = 1 << 20

// doiProbe returns the DOI proxy API request that decides raw, when raw is a
// link to a DOI on doi.org, dx.doi.org or www.doi.org. The query and the
// fragment are dropped: they are not part of the DOI (a "?" or "#" that is must
// be written %3F or %23). False means "not one of those": fetch the URL itself.
func doiProbe(raw, base string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false
	}
	switch strings.ToLower(u.Host) {
	case "doi.org", "dx.doi.org", "www.doi.org":
	default:
		return "", false
	}
	// u.Path is the link's path decoded exactly once.
	doi := strings.TrimPrefix(u.Path, "/")
	prefix, suffix, _ := strings.Cut(doi, "/")
	if !strings.HasPrefix(prefix, "10.") || suffix == "" {
		return "", false
	}
	return base + "/api/handles/" + escapeDOI(doi), true
}

// escapeDOI percent-encodes a decoded DOI for the proxy's path: every byte
// outside the set below (so % " # space ? < > { } ^ [ ] ` | \ + and non-ASCII
// UTF-8 are encoded), and the slash next to a "." or ".." segment, which a
// client or a server would otherwise resolve away.
func escapeDOI(doi string) string {
	const hexDigits = "0123456789ABCDEF"
	segs := strings.Split(doi, "/")
	var b strings.Builder
	for i, s := range segs {
		if i > 0 {
			if dotSegment(segs[i-1]) || (i == len(segs)-1 && dotSegment(s)) {
				b.WriteString("%2F")
			} else {
				b.WriteByte('/')
			}
		}
		for j := 0; j < len(s); j++ {
			c := s[j]
			if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-._~!$&'()*,;=:@", c) >= 0 {
				b.WriteByte(c)
				continue
			}
			b.Write([]byte{'%', hexDigits[c>>4], hexDigits[c&15]})
		}
	}
	return b.String()
}

func dotSegment(s string) bool { return s == "." || s == ".." }

// judgeDOI reads one proxy API answer. Only HTTP 200 with responseCode 1 and a
// URL value passes; only HTTP 404 with responseCode 100 says the DOI does not
// exist; anything the proxy did not clearly say is Flaky, never a pass.
func judgeDOI(resp *http.Response) (Class, string) {
	status := "HTTP " + strconv.Itoa(resp.StatusCode)
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDOIBody+1))
	if err != nil {
		return Flaky, status + ": answer cut short: " + err.Error()
	}
	if len(body) > maxDOIBody {
		return Flaky, status + ": answer larger than " + strconv.Itoa(maxDOIBody) + " bytes"
	}
	var rec struct {
		ResponseCode int `json:"responseCode"`
		Values       []struct {
			Type string `json:"type"`
		} `json:"values"`
	}
	if err := json.Unmarshal(body, &rec); err != nil {
		return Flaky, status + ": not the DOI proxy's JSON"
	}
	const noURL = "DOI is registered but has no URL value"
	switch {
	case resp.StatusCode == http.StatusOK && rec.ResponseCode == 1:
		for _, v := range rec.Values {
			if v.Type == "URL" {
				return OK, ""
			}
		}
		return Dead, noURL
	case resp.StatusCode == http.StatusOK && rec.ResponseCode == 200:
		return Dead, noURL
	case resp.StatusCode == http.StatusNotFound && rec.ResponseCode == 100:
		return Dead, "DOI not found"
	}
	return Flaky, status + " with responseCode " + strconv.Itoa(rec.ResponseCode)
}
