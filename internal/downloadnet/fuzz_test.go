package downloadnet

import "testing"

func FuzzParseSubscription(f *testing.F) {
	f.Add([]byte("http://127.0.0.1:8080\n"))
	f.Add([]byte("proxies:\n  - {name: local, type: socks5, server: 127.0.0.1, port: 1080}\n"))
	f.Add([]byte("proxies: [\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		nodes, err := parseSubscription(data)
		if err != nil {
			return
		}
		if len(nodes) > maxSubscriptionNodes {
			t.Fatalf("node limit exceeded: %d", len(nodes))
		}
		for _, node := range nodes {
			if len(node.ID) != 64 || node.Name == "" {
				t.Fatalf("invalid parsed node: %#v", node)
			}
			if node.Supported && !node.RequiresCore {
				if _, err := parseProxyURL(node.ProxyURL, true); err != nil {
					t.Fatalf("invalid lightweight proxy: %v", err)
				}
			}
		}
	})
}
