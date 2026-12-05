package vertex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestWaitingVertexTokenRequestCanCancel(t *testing.T) {
	_, privateKey := generateTestKey(t)
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(started)
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)

	credential := &Credential{
		ProjectID: "test-project", ClientEmail: "oauth@example.invalid",
		TokenURI: server.URL, PrivateKeyPEM: privateKey,
	}
	leader, cancelLeader := context.WithCancel(t.Context())
	defer cancelLeader()
	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		_, _ = refreshAuth(leader, credential)
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("OAuth exchange did not start")
	}

	waiter, cancelWaiter := context.WithTimeout(t.Context(), 80*time.Millisecond)
	defer cancelWaiter()
	waiterDone := make(chan error, 1)
	go func() {
		_, err := refreshAuth(waiter, credential)
		waiterDone <- err
	}()
	select {
	case err := <-waiterDone:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("waiting refresh returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("waiting caller stayed blocked behind the OAuth exchange")
	}

	cancelLeader()
	select {
	case <-leaderDone:
	case <-time.After(3 * time.Second):
		t.Fatal("OAuth exchange did not stop after cancellation")
	}
}

func TestVertexTokenCacheUsesCurrentPrivateKey(t *testing.T) {
	_, firstKey := generateTestKey(t)
	_, secondKey := generateTestKey(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"access_token":"synthetic-%d","expires_in":3600}`, calls.Add(1))
	}))
	t.Cleanup(server.Close)
	newCredential := func(privateKey string) *Credential {
		return &Credential{
			ProjectID: "test-project", ClientEmail: "oauth@example.invalid",
			TokenURI: server.URL, PrivateKeyPEM: privateKey,
		}
	}
	for i, credential := range []*Credential{newCredential(firstKey), newCredential(firstKey), newCredential(secondKey)} {
		want := "synthetic-1"
		if i == 2 {
			want = "synthetic-2"
		}
		token, err := refreshAuth(t.Context(), credential)
		if err != nil || token != want {
			t.Fatalf("exchange %d returned %q, %v, want %q", i, token, err, want)
		}
	}
}

func TestLateVertexTokenDoesNotRepopulateClearedCache(t *testing.T) {
	_, privateKey := generateTestKey(t)
	started := make(chan struct{})
	unblock := make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			_, _ = io.Copy(io.Discard, r.Body)
			close(started)
			select {
			case <-unblock:
			case <-r.Context().Done():
				return
			}
			_, _ = io.WriteString(w, `{"access_token":"before-reset","expires_in":3600}`)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"after-reset","expires_in":3600}`)
	}))
	t.Cleanup(server.Close)
	credential := &Credential{
		ProjectID: "test-project", ClientEmail: "oauth@example.invalid",
		TokenURI: server.URL, PrivateKeyPEM: privateKey,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		_, err := refreshAuth(ctx, credential)
		finished <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("first OAuth exchange did not start")
	}
	clearTokenCache()
	token, err := refreshAuth(ctx, credential)
	if err != nil || token != "after-reset" {
		t.Fatalf("exchange after reset returned %q, %v", token, err)
	}
	close(unblock)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	token, err = refreshAuth(ctx, credential)
	if err != nil || token != "after-reset" || calls.Load() != 2 {
		t.Fatalf("cached token after a late exchange = %q, %v, calls=%d", token, err, calls.Load())
	}
}
