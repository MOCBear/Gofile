package remote

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"gofile/internal/model"

	"golang.org/x/crypto/ssh"
)

type fakeBackend struct{}

type recordingBackend struct {
	fakeBackend
	deleteCalls int
}

func (b *recordingBackend) Delete(name string, directory bool) error {
	b.deleteCalls++
	return nil
}

func (fakeBackend) List(root string) ([]model.Entry, error) {
	return []model.Entry{{Name: "folder", Path: root + "/folder", Directory: true}}, nil
}
func (fakeBackend) Open(string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("data")), nil
}
func (fakeBackend) Write(string, io.Reader) error { return nil }
func (fakeBackend) Mkdir(string) error            { return nil }
func (fakeBackend) Delete(string, bool) error     { return nil }
func (fakeBackend) Rename(string, string) error   { return nil }
func (fakeBackend) Close() error                  { return nil }

func TestConnectionPaths(t *testing.T) {
	connection := &Connection{Root: "/base", backend: fakeBackend{}}
	entries, err := connection.List("")
	if err != nil || len(entries) != 1 || entries[0].Path != "folder" {
		t.Fatalf("entries=%#v err=%v", entries, err)
	}
	for _, invalid := range []string{"../outside", "/absolute", "a/../../outside"} {
		if _, err := connection.List(invalid); err == nil {
			t.Errorf("expected %q to be rejected", invalid)
		}
	}
	reader, err := connection.Open("folder/file.txt")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(reader)
	reader.Close()
	if !bytes.Equal(data, []byte("data")) {
		t.Fatalf("data=%q", data)
	}
}

func TestConnectionRejectsRootDelete(t *testing.T) {
	backend := &recordingBackend{}
	connection := &Connection{Root: "/base", backend: backend}
	for _, rel := range []string{"", ".", "./", "/", "../"} {
		if err := connection.Delete(rel, true); err == nil {
			t.Errorf("expected root delete %q to be rejected", rel)
		}
	}
	if backend.deleteCalls != 0 {
		t.Fatalf("backend received %d delete calls", backend.deleteCalls)
	}
}

func TestUnsupportedProtocol(t *testing.T) {
	manager := NewManager()
	if _, err := manager.Connect(context.Background(), Config{Protocol: "unknown", Address: "example"}); err == nil {
		t.Fatal("expected unsupported protocol error")
	}
}

func TestRemoteConnectionLimit(t *testing.T) {
	manager := NewManagerWithLimit(1)
	manager.connections["existing"] = &Connection{backend: fakeBackend{}}
	if _, err := manager.Connect(context.Background(), Config{Protocol: "webdav", Address: "127.0.0.1:1"}); err == nil {
		t.Fatal("expected remote connection limit")
	}
}

func TestHandshakeCancellation(t *testing.T) {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	for _, protocol := range []string{"smb", "sftp"} {
		t.Run(protocol, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			accepted := make(chan net.Conn, 1)
			go func() {
				conn, err := listener.Accept()
				if err == nil {
					accepted <- conn
				}
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			config := Config{Protocol: protocol, Address: listener.Addr().String(), Share: "share", HostKey: string(ssh.MarshalAuthorizedKey(signer.PublicKey()))}
			started := time.Now()
			if protocol == "smb" {
				_, err = newSMB(ctx, config)
			} else {
				_, err = newSFTP(ctx, config)
			}
			if err == nil || time.Since(started) > 3*time.Second {
				t.Fatalf("handshake did not cancel promptly: %v", err)
			}
			select {
			case conn := <-accepted:
				conn.Close()
			default:
			}
		})
	}
}

func TestSFTPHostKeyVerification(t *testing.T) {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	config := Config{HostKey: string(ssh.MarshalAuthorizedKey(signer.PublicKey()))}
	callback, err := hostKeyCallback(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := callback("example:22", nil, signer.PublicKey()); err != nil {
		t.Fatalf("valid host key rejected: %v", err)
	}
	_, otherPrivate, _ := ed25519.GenerateKey(rand.Reader)
	other, _ := ssh.NewSignerFromKey(otherPrivate)
	if err := callback("example:22", nil, other.PublicKey()); err == nil {
		t.Fatal("mismatched host key accepted")
	}
}
