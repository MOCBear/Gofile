package main

import "testing"

func TestBrowserURL(t *testing.T) {
	tests := map[string]string{
		"127.0.0.1:8080": "http://127.0.0.1:8080",
		"0.0.0.0:8080":   "http://127.0.0.1:8080",
		":8080":          "http://127.0.0.1:8080",
		"[::]:8080":      "http://127.0.0.1:8080",
		"[::1]:8080":     "http://[::1]:8080",
		"192.168.1.2:80": "http://192.168.1.2:80",
	}
	for input, expected := range tests {
		if actual := browserURL(input); actual != expected {
			t.Errorf("browserURL(%q)=%q, want %q", input, actual, expected)
		}
	}
}

func TestAllowedHostsIncludesLoopback(t *testing.T) {
	hosts := allowedHosts("127.0.0.1")
	seen := make(map[string]bool)
	for _, host := range hosts {
		seen[host] = true
	}
	for _, expected := range []string{"127.0.0.1", "localhost", "::1"} {
		if !seen[expected] {
			t.Errorf("missing host %q in %#v", expected, hosts)
		}
	}
}
