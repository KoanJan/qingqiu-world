package main

import (
	"context"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"qingqiu-world-server/internal/realtime"
)

func TestHTTPShutdownDrainsExistingRequest(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
			w.WriteHeader(http.StatusNoContent)
		case <-r.Context().Done():
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})}
	hub := realtime.NewHub()
	sub := hub.Subscribe(1)
	defer sub.Close()
	stopped := make(chan error, 1)
	go func() { stopped <- serveHTTP(ctx, srv, listener, hub) }()
	response := make(chan int, 1)
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	go func() {
		res, err := client.Get("http://" + listener.Addr().String())
		if err != nil {
			response <- 0
			return
		}
		_ = res.Body.Close()
		response <- res.StatusCode
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("HTTP request did not start")
	}
	cancel()
	select {
	case _, ok := <-sub.Notifications():
		if ok {
			t.Fatal("unexpected notification instead of shutdown")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SSE connection did not close during HTTP shutdown")
	}
	newSub := hub.Subscribe(1)
	defer newSub.Close()
	select {
	case _, ok := <-newSub.Notifications():
		if ok {
			t.Fatal("new SSE connection received a notification during shutdown")
		}
	default:
		t.Fatal("hub accepted a subscription during shutdown")
	}
	if conn, err := net.DialTimeout("tcp", listener.Addr().String(), time.Second); err == nil {
		_ = conn.Close()
		t.Fatal("HTTP listener accepted a connection during shutdown")
	}
	select {
	case err := <-stopped:
		t.Fatalf("HTTP shutdown returned before the request finished: %v", err)
	default:
	}
	close(release)
	if status := <-response; status != http.StatusNoContent {
		t.Fatalf("in-flight request did not finish normally: HTTP %d", status)
	}
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
}

func TestHTTPShutdownWaitsForHandlerAfterCancelingRequest(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	requestCanceled := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	finish := func() { releaseOnce.Do(func() { close(release) }) }
	defer finish()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(requestCanceled)
		<-release
		w.WriteHeader(http.StatusNoContent)
	})}
	stopped := make(chan error, 1)
	go func() { stopped <- serveHTTP(ctx, srv, listener, realtime.NewHub()) }()
	client := &http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	connectionClosed := make(chan struct{})
	go func() {
		defer close(connectionClosed)
		res, err := client.Get("http://" + listener.Addr().String())
		if err == nil {
			_ = res.Body.Close()
		}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("HTTP request did not start")
	}
	cancel()
	select {
	case <-requestCanceled:
	case <-time.After(httpDrainTimeout + 2*time.Second):
		t.Fatal("shutdown did not cancel the request after its grace period")
	}
	select {
	case <-connectionClosed:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown did not close the connection before waiting for its handler")
	}
	select {
	case err := <-stopped:
		t.Fatalf("shutdown returned while the canceled handler was still running: %v", err)
	default:
	}
	finish()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("HTTP server did not stop after the handler returned")
	}
}
