package main

import (
	"net"
	"testing"
)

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

func TestFallbackAddresses(t *testing.T) {
	tests := []struct {
		addr     string
		attempts int
		want     []string
	}{
		{"127.0.0.1:8080", 2, []string{"127.0.0.1:8081", "127.0.0.1:8082"}},
		{"127.0.0.1:65534", 5, []string{"127.0.0.1:65535"}},
		{"[::1]:8080", 1, []string{"[::1]:8081"}},
		{"127.0.0.1:65535", 3, nil},
		{"127.0.0.1:0", 3, nil},
		{"127.0.0.1:abc", 3, nil},
		{"127.0.0.1:8080", 0, nil},
		{"127.0.0.1", 3, nil},
	}
	for _, test := range tests {
		got := fallbackAddresses(test.addr, test.attempts)
		if len(got) != len(test.want) {
			t.Errorf("fallbackAddresses(%q, %d) = %#v, want %#v", test.addr, test.attempts, got, test.want)
			continue
		}
		for index := range got {
			if got[index] != test.want[index] {
				t.Errorf("fallbackAddresses(%q, %d) = %#v, want %#v", test.addr, test.attempts, got, test.want)
				break
			}
		}
	}
}

// TestListenWithFallbackPicksAnotherPort 占用一个回环端口后确认会改用相邻端口，
// 并且实际返回的端口与冲突端口不同。
func TestListenWithFallbackPicksAnotherPort(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听占用端口失败：%v", err)
	}
	defer occupied.Close()
	addr := occupied.Addr().String()

	listener, switched, err := listenWithFallback(addr, true)
	if err != nil {
		t.Fatalf("listenWithFallback(%q) 返回错误：%v", addr, err)
	}
	defer listener.Close()
	if !switched {
		t.Fatal("端口已被占用，但 listenWithFallback 未标记切换")
	}
	if actual := listener.Addr().String(); actual == addr {
		t.Fatalf("listenWithFallback 返回了冲突地址 %q", actual)
	}
}

func TestListenWithFallbackDisabled(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听占用端口失败：%v", err)
	}
	defer occupied.Close()
	addr := occupied.Addr().String()

	listener, switched, err := listenWithFallback(addr, false)
	if err == nil {
		listener.Close()
		t.Fatalf("关闭端口回退后仍成功监听 %q", addr)
	}
	if switched {
		t.Fatal("关闭端口回退后不应标记切换")
	}
}

func TestResolveOpen(t *testing.T) {
	tests := []struct {
		name      string
		flagValue bool
		explicit  bool
		loopback  bool
		want      bool
	}{
		{"显式开启", true, true, false, true},
		{"显式关闭", false, true, true, false},
		{"未显式设置的回环监听", false, false, true, true},
		{"未显式设置的非回环监听", false, false, false, false},
	}
	for _, test := range tests {
		if got := resolveOpen(test.flagValue, test.explicit, test.loopback); got != test.want {
			t.Errorf("resolveOpen(%v, %v, %v) = %v, want %v", test.flagValue, test.explicit, test.loopback, got, test.want)
		}
	}
}
