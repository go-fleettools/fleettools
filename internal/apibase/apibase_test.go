package apibase

import "testing"

func TestCheck(t *testing.T) {
	for _, c := range []struct {
		base  string
		allow []string
		ok    bool
	}{
		{"https://api.github.com", nil, true},
		{"https://API.github.com/", nil, true},
		{"https://api.github.com:443", nil, true},
		{"https://evil.example", nil, false},
		{"https://api.github.com.evil.example", nil, false},
		{"https://api.github.com:8443", nil, false},
		{"https://api.github.com@evil.example", nil, false},
		{"https://user:pw@api.github.com", nil, false},
		{"http://api.github.com", nil, false},
		{"https://ghe.corp.example/api/v3", []string{"ghe.corp.example"}, true},
		{"https://GHE.corp.example/api/v3", []string{"ghe.corp.example"}, true},
		{"https://ghe.corp.example/api/v3", []string{"other.example"}, false},
		{"http://ghe.corp.example", []string{"ghe.corp.example"}, false},
		{"http://127.0.0.1:8080", nil, true},
		{"http://[::1]:8080", nil, true},
		{"http://127.0.0.1", nil, false},
		{"http://127.0.0.1:1@evil.example/", nil, false},
		{"http://127.0.0.1.evil.example:80", nil, false},
		{"ftp://api.github.com", nil, false},
		{"", nil, false},
		{"https://", nil, false},
		{"https://api.github.com%zz", nil, false},
	} {
		err := Check(c.base, c.allow)
		if (err == nil) != c.ok {
			t.Errorf("Check(%q, %v) = %v, want ok=%v", c.base, c.allow, err, c.ok)
		}
	}
}

func TestCheckRefusesQueryAndFragment(t *testing.T) {
	for _, b := range []string{
		"https://api.github.com?x=", "https://api.github.com/?x=", "https://api.github.com?",
		"https://api.github.com#f", "https://api.github.com/#", "https://api.github.com/x?y#z",
		"http://127.0.0.1:8080?x=", "http://127.0.0.1:8080/?", "http://127.0.0.1:8080#f", "http://127.0.0.1:8080/#",
	} {
		if err := Check(b, nil); err == nil {
			t.Errorf("Check(%q) = nil; want a refusal", b)
		}
	}
	for _, b := range []string{"https://api.github.com", "https://api.github.com/", "http://127.0.0.1:8080"} {
		if err := Check(b, nil); err != nil {
			t.Errorf("Check(%q) = %v; want nil", b, err)
		}
	}
}
