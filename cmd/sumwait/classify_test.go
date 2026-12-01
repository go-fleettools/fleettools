package main

import (
	"encoding/json"
	"strings"
	"testing"

	"golang.org/x/mod/module"
)

// Only go's own words decide the verdict; the body of an HTTP error ("server
// response:") is written by a proxy and decides nothing.
func TestClassifyIgnoresTheServerResponseBody(t *testing.T) {
	m := module.Version{Path: "example.com/m", Version: "v1.0.0"}
	pre := "example.com/m@v1.0.0: "
	read := "reading https://p/example.com/m/@v/v1.0.0.info: 404 Not Found\n\tserver response: "
	for _, c := range []struct {
		name, msg  string
		ans        answer
		fatalStart string // "" for no fatal
	}{
		{"spoofed security", pre + read + "SECURITY ERROR", notYet, ""},
		{"spoofed permanent", pre + read + permanent[0], notYet, ""},
		{"real security", pre + "verifying module: " + securityMarker + "\ndownloaded: h1:x\n\tserver response: ok", unread, securityMarker},
		{"security alone", securityMarker, unread, securityMarker},
		{"real permanent", pre + permanent[0] + " 1.99\n\tserver response: x", unread, "example.com/m@v1.0.0: " + permanent[0]},
		{"permanent alone", permanent[0], unread, permanent[0]},
		{"plain 404", pre + read + "not found", notYet, ""},
	} {
		j, _ := json.Marshal(map[string]string{"Path": m.Path, "Version": m.Version, "Error": c.msg})
		ans, _, fatal := classify(m, j, nil, nil)
		if ans != c.ans || (c.fatalStart == "") != (fatal == "") || !strings.HasPrefix(fatal, c.fatalStart) {
			t.Errorf("%s: answer %v fatal %q, want %v / %q", c.name, ans, fatal, c.ans, c.fatalStart)
		}
	}
}
