package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestBusConnectHonorsCallerContext(t *testing.T) {
	requestStarted := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select { case requestStarted <- struct{}{}: default: }
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(server.Close)

	bus := &Bus{url: server.URL, tok: "bus-secret"}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, _, err := bus.connect(ctx, Client{Name:"test-client",ClientID:"test-client",Role:"commander"})
	if err == nil { t.Fatal("Bus MCP handshake unexpectedly succeeded against a non-responsive server") }
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("Bus MCP handshake ignored caller deadline: elapsed=%s", elapsed)
	}
	select {
	case <-requestStarted:
	default:
		t.Fatal("test server did not receive the Bus MCP handshake request")
	}
}
