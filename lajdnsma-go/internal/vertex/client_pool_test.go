package vertex

import (
	"errors"
	"net/http"
	"testing"
)

type countedTransport struct {
	closed int
}

func (t *countedTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unexpected request")
}

func (t *countedTransport) CloseIdleConnections() { t.closed++ }

func TestClientPoolResetWaitsForOutstandingUsers(t *testing.T) {
	pool := newClientPool()
	key := poolKey{Kind: "express", Endpoint: "https://example.invalid"}
	firstTransport := &countedTransport{}
	first, releaseFirst := pool.acquire(key, func() *http.Client {
		return &http.Client{Transport: firstTransport}
	})
	second, releaseSecond := pool.acquire(key, func() *http.Client {
		t.Fatal("client was not reused")
		return nil
	})
	if second != first {
		t.Fatal("client was not reused")
	}

	pool.reset("express")
	replacement, releaseReplacement := pool.acquire(key, newUpstreamHTTPClient)
	defer releaseReplacement()
	if replacement == first || firstTransport.closed != 0 {
		t.Fatal("reset reused or closed a client still in use")
	}
	releaseFirst()
	releaseFirst()
	if firstTransport.closed != 0 {
		t.Fatal("one request released another user's reference")
	}
	releaseSecond()
	if firstTransport.closed != 1 {
		t.Fatalf("retired transport was closed %d times", firstTransport.closed)
	}
}
