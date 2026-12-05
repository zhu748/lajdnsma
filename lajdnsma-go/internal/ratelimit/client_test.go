package ratelimit

import (
	"net/http/httptest"
	"testing"
)

func TestClientIPHonorsOnlyConfiguredProxyHops(t *testing.T) {
	trusted, invalid := ParseTrustedProxies([]string{"10.0.0.0/8", "2001:db8:1::1", "invalid"})
	if len(trusted) != 2 || len(invalid) != 1 {
		t.Fatalf("trusted = %v, invalid = %v", trusted, invalid)
	}
	for _, tc := range []struct {
		peer      string
		forwarded []string
		want      string
	}{
		{"203.0.113.8:123", []string{"198.51.100.1"}, "203.0.113.8"},
		{"[::ffff:10.0.0.1]:123", []string{"198.51.100.12, 203.0.113.3", "10.0.0.2"}, "203.0.113.3"},
		{"[2001:db8:1::1]:123", []string{"2001:db8:2::7"}, "2001:db8:2::7"},
		{"10.0.0.1:123", []string{"198.51.100.1, invalid"}, "10.0.0.1"},
	} {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = tc.peer
		for _, line := range tc.forwarded {
			req.Header.Add("X-Forwarded-For", line)
		}
		if got := ClientIP(req, trusted); got != tc.want {
			t.Errorf("ClientIP(%s, %v) = %s, want %s", tc.peer, tc.forwarded, got, tc.want)
		}
	}
}
