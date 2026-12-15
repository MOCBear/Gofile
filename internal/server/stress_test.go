package server

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestStressConcurrentHTTPRequests(t *testing.T) {
	if os.Getenv("GOFILE_STRESS") != "1" {
		t.Skip("set GOFILE_STRESS=1 to run stress tests")
	}
	env := newTestEnvironment(t, "")
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer slog.SetDefault(previousLogger)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 128
	transport.MaxIdleConnsPerHost = 100
	transport.MaxConnsPerHost = 100
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second}
	defer transport.CloseIdleConnections()
	const workers = 100
	const requestsPerWorker = 100
	var failures atomic.Int64
	var wait sync.WaitGroup
	wait.Add(workers)
	for worker := 0; worker < workers; worker++ {
		go func() {
			defer wait.Done()
			for request := 0; request < requestsPerWorker; request++ {
				response, err := client.Get(env.server.URL + "/api/health")
				if err != nil {
					failures.Add(1)
					continue
				}
				_, err = io.Copy(io.Discard, response.Body)
				response.Body.Close()
				if err != nil || response.StatusCode != http.StatusOK {
					failures.Add(1)
				}
			}
		}()
	}
	wait.Wait()
	if failures.Load() != 0 {
		t.Fatalf("%d/%d requests failed", failures.Load(), workers*requestsPerWorker)
	}
}

func TestOversizedJSONIsRejected(t *testing.T) {
	env := newTestEnvironment(t, "")
	response, _ := env.request(t, http.MethodPost, "/api/operation", []byte(fmt.Sprintf(`{"action":"mkdir","path":"%s"}`, string(make([]byte, 70<<10)))), map[string]string{"Content-Type": "application/json"})
	if response.StatusCode == http.StatusOK || response.StatusCode == http.StatusAccepted {
		t.Fatalf("oversized JSON status=%d", response.StatusCode)
	}
}
