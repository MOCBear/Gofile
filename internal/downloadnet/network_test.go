package downloadnet

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gofile/internal/profiles"
	"gofile/internal/secrets"
)

func TestValidateSelection(t *testing.T) {
	valid := []Selection{{}, {Mode: "direct"}, {Mode: "manual", ProxyURL: "socks5://127.0.0.1:1080"}, {Mode: "subscription", SubscriptionID: "sub", NodeID: "node"}}
	for _, selection := range valid {
		if err := ValidateSelection(selection); err != nil {
			t.Fatalf("valid selection rejected: %#v: %v", selection, err)
		}
	}
	invalid := []Selection{{Mode: "unknown"}, {Mode: "direct", ProxyURL: "http://127.0.0.1:8080"}, {Mode: "manual"}, {Mode: "manual", ProxyURL: "file:///tmp/proxy"}, {Mode: "manual", ProxyURL: "socks5://127.0.0.1:99999"}, {Mode: "subscription", SubscriptionID: "sub"}}
	for _, selection := range invalid {
		if err := ValidateSelection(selection); err == nil {
			t.Fatalf("invalid selection accepted: %#v", selection)
		}
	}
}

func TestImportClashSubscriptionAndConnect(t *testing.T) {
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`proxies:
  - name: local-http
    type: http
    server: 127.0.0.1
    port: 8888
  - name: local-socks
    type: socks5
    server: 127.0.0.1
    port: 1080
  - name: encrypted
    type: ss
    server: example.com
    port: 8388
    cipher: aes-128-gcm
    password: secret
`))
	}))
	defer source.Close()
	manager := NewManager()
	defer manager.Close()
	subscription, err := manager.Import(context.Background(), source.URL)
	if err != nil {
		t.Fatal(err)
	}
	if len(subscription.Nodes) != 3 || !subscription.Nodes[0].Supported || subscription.Nodes[0].RequiresCore || !subscription.Nodes[2].RequiresCore {
		t.Fatalf("unexpected nodes: %#v", subscription.Nodes)
	}
	connection, err := manager.Connect(context.Background(), Selection{Mode: "subscription", SubscriptionID: subscription.ID, NodeID: subscription.Nodes[0].ID})
	if err != nil || connection.HTTPProxy == nil || connection.Label == "" {
		t.Fatalf("connection=%#v err=%v", connection, err)
	}
	if _, err := manager.Connect(context.Background(), Selection{Mode: "subscription", SubscriptionID: subscription.ID, NodeID: subscription.Nodes[2].ID}); err == nil {
		t.Fatal("core node connected without enabling core")
	}
}

func TestParseBase64SubscriptionAndInvalidYAML(t *testing.T) {
	list := "http://127.0.0.1:8080\nsocks5://user:pass@localhost:1080\n"
	nodes, err := parseSubscription([]byte(base64.StdEncoding.EncodeToString([]byte(list))))
	if err != nil || len(nodes) != 2 {
		t.Fatalf("nodes=%#v err=%v", nodes, err)
	}
	if nodes[1].ProxyURL == "" || !nodes[1].Supported {
		t.Fatalf("SOCKS5 node not recognized: %#v", nodes[1])
	}
	_, err = parseSubscription([]byte("proxies:\n  - {name: same, type: http, server: localhost, port: 80}\n  - {name: same, type: socks5, server: localhost, port: 1080}\n"))
	if err == nil || !strings.Contains(err.Error(), "重复") {
		t.Fatalf("duplicate nodes accepted: %v", err)
	}
}

func TestSubscriptionKeyringPersistenceAndManualSecret(t *testing.T) {
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("proxies:\n  - name: secure\n    type: http\n    server: 127.0.0.1\n    port: 8080\n    username: user\n    password: subscription-secret\n"))
	}))
	defer source.Close()
	profileStore, _ := profiles.NewStore("")
	secretService := secrets.NewService(secrets.NewMemoryBackend(), func() bool { return true })
	manager := NewManager()
	manager.ConfigureSecrets(secretService, profileStore)
	subscription, err := manager.Import(context.Background(), source.URL)
	if err != nil || subscription.CredentialStorage != secrets.StorageKeyring {
		t.Fatalf("subscription=%#v err=%v", subscription, err)
	}
	if subscription.Nodes[0].ProxyURL != "" || subscription.Nodes[0].Raw != nil {
		t.Fatalf("node was not scrubbed: %#v", subscription.Nodes[0])
	}
	connection, err := manager.Connect(context.Background(), Selection{Mode: "subscription", SubscriptionID: subscription.ID, NodeID: subscription.Nodes[0].ID})
	if err != nil || connection.HTTPProxy == nil {
		t.Fatalf("connection=%#v err=%v", connection, err)
	}
	password, _ := connection.HTTPProxy.User.Password()
	if password != "subscription-secret" {
		t.Fatalf("secret was not restored")
	}
	restarted := NewManager()
	restarted.ConfigureSecrets(secretService, profileStore)
	if _, err := restarted.Connect(context.Background(), Selection{Mode: "subscription", SubscriptionID: subscription.ID, NodeID: subscription.Nodes[0].ID}); err != nil {
		t.Fatal(err)
	}
	reference, _, err := secretService.Put("proxy", "socks5://user:proxy-secret@127.0.0.1:1080")
	if err != nil {
		t.Fatal(err)
	}
	connection, err = restarted.Connect(context.Background(), Selection{Mode: "manual", SecretRef: reference})
	if err != nil || connection.SOCKSProxy == nil {
		t.Fatalf("manual connection=%#v err=%v", connection, err)
	}
}

func TestLargeSubscriptionFallsBackToMemory(t *testing.T) {
	var document strings.Builder
	document.WriteString("proxies:\n  - name: large\n    type: ss\n    server: example.com\n    port: 8388\n    cipher: aes-128-gcm\n    password: test\n")
	for index := range 20 {
		fmt.Fprintf(&document, "    padding%02d: %s\n", index, strings.Repeat("x", 60000))
	}
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(document.String()))
	}))
	defer source.Close()
	profileStore, _ := profiles.NewStore("")
	manager := NewManager()
	manager.ConfigureSecrets(secrets.NewService(secrets.NewMemoryBackend(), func() bool { return true }), profileStore)
	subscription, err := manager.Import(context.Background(), source.URL)
	if err != nil || subscription.CredentialStorage != secrets.StorageMemory {
		t.Fatalf("storage=%s err=%v", subscription.CredentialStorage, err)
	}
	if len(profileStore.List("subscription")) != 0 {
		t.Fatal("large subscription was persisted to keyring profile")
	}
}
