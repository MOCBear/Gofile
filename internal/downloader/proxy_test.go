package downloader

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"gofile/internal/downloadnet"
)

func TestHTTPManualProxyAndDirectIgnoresEnvironment(t *testing.T) {
	content := []byte("downloaded through task proxy")
	var originHits atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		originHits.Add(1)
		_, _ = w.Write(content)
	}))
	defer origin.Close()
	var proxyHits atomic.Int32
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		if r.URL.Host == "" {
			t.Error("proxy request did not use absolute URI")
		}
		_, _ = w.Write(content)
	}))
	defer proxyServer.Close()
	manager := downloadnet.NewManager()
	connection, err := manager.Connect(context.Background(), downloadnet.Selection{Mode: "manual", ProxyURL: proxyServer.URL})
	if err != nil {
		t.Fatal(err)
	}
	store, root := newDownloadStore(t)
	one := 1
	req := Request{URL: origin.URL + "/file.bin", Name: "proxy.bin", Segments: &one, Connection: connection}
	if err := Download(context.Background(), store, req, 1024, nil); err != nil {
		t.Fatal(err)
	}
	actual, err := os.ReadFile(filepath.Join(root, "proxy.bin"))
	if err != nil || string(actual) != string(content) || proxyHits.Load() != 1 || originHits.Load() != 0 {
		t.Fatalf("proxy data=%q err=%v proxyHits=%d originHits=%d", actual, err, proxyHits.Load(), originHits.Load())
	}
	t.Setenv("HTTP_PROXY", proxyServer.URL)
	t.Setenv("http_proxy", proxyServer.URL)
	req.Name = "direct.bin"
	req.Connection = downloadnet.DirectConnection()
	if err := Download(context.Background(), store, req, 1024, nil); err != nil {
		t.Fatal(err)
	}
	if originHits.Load() != 1 || proxyHits.Load() != 1 {
		t.Fatalf("direct request used environment proxy: origin=%d proxy=%d", originHits.Load(), proxyHits.Load())
	}
}

func TestSOCKS5ProxyDownload(t *testing.T) {
	content := []byte("SOCKS5 task download")
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(content)
	}))
	defer origin.Close()
	address, connections := startSOCKS5Tunnel(t)
	manager := downloadnet.NewManager()
	connection, err := manager.Connect(context.Background(), downloadnet.Selection{Mode: "manual", ProxyURL: "socks5://" + address})
	if err != nil {
		t.Fatal(err)
	}
	store, root := newDownloadStore(t)
	one := 1
	req := Request{URL: origin.URL + "/file.bin", Name: "socks.bin", Segments: &one, Connection: connection}
	if err := Download(context.Background(), store, req, 1024, nil); err != nil {
		t.Fatal(err)
	}
	actual, err := os.ReadFile(filepath.Join(root, "socks.bin"))
	if err != nil || string(actual) != string(content) || connections.Load() == 0 {
		t.Fatalf("SOCKS data=%q err=%v connections=%d", actual, err, connections.Load())
	}
}

func startSOCKS5Tunnel(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	connections := &atomic.Int32{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			go handleSOCKS5(connection)
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("SOCKS5 server did not stop")
		}
	})
	return listener.Addr().String(), connections
}

func handleSOCKS5(connection net.Conn) {
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(30 * time.Second))
	reader := bufio.NewReader(connection)
	header := make([]byte, 2)
	if _, err := io.ReadFull(reader, header); err != nil || header[0] != 5 {
		return
	}
	methods := make([]byte, int(header[1]))
	if _, err := io.ReadFull(reader, methods); err != nil {
		return
	}
	if _, err := connection.Write([]byte{5, 0}); err != nil {
		return
	}
	request := make([]byte, 4)
	if _, err := io.ReadFull(reader, request); err != nil || request[1] != 1 {
		return
	}
	var host string
	switch request[3] {
	case 1:
		address := make([]byte, 4)
		if _, err := io.ReadFull(reader, address); err != nil {
			return
		}
		host = net.IP(address).String()
	case 3:
		length, err := reader.ReadByte()
		if err != nil {
			return
		}
		address := make([]byte, int(length))
		if _, err := io.ReadFull(reader, address); err != nil {
			return
		}
		host = string(address)
	case 4:
		address := make([]byte, 16)
		if _, err := io.ReadFull(reader, address); err != nil {
			return
		}
		host = net.IP(address).String()
	default:
		return
	}
	port := make([]byte, 2)
	if _, err := io.ReadFull(reader, port); err != nil {
		return
	}
	target, err := net.DialTimeout("tcp", net.JoinHostPort(host, fmt.Sprintf("%d", binary.BigEndian.Uint16(port))), 10*time.Second)
	if err != nil {
		_, _ = connection.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	defer target.Close()
	if _, err := connection.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	_ = connection.SetDeadline(time.Time{})
	_ = target.SetDeadline(time.Time{})
	finished := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(target, reader)
		if tcp, ok := target.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
		finished <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(connection, target)
		if tcp, ok := connection.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
		finished <- struct{}{}
	}()
	<-finished
}
