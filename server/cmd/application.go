package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"
	"syscall"
	"time"

	"qingqiu-world-server/cmd/internal/startupprotocol"
	"qingqiu-world-server/internal/api"
	"qingqiu-world-server/internal/config"
	applogger "qingqiu-world-server/internal/logger"
	notificationrouter "qingqiu-world-server/internal/notification/router"
	"qingqiu-world-server/internal/realtime"
	"qingqiu-world-server/internal/service/embedding"
	"qingqiu-world-server/internal/service/eventqueue"
	"qingqiu-world-server/internal/service/experience"
	"qingqiu-world-server/internal/service/jinshu"
	"qingqiu-world-server/internal/service/kb"
	"qingqiu-world-server/internal/service/llm"
	"qingqiu-world-server/internal/service/memory"
	"qingqiu-world-server/internal/service/runtime"
	"qingqiu-world-server/internal/service/speech"
)

const httpDrainTimeout = 3 * time.Second

// runApplication wires the service dependencies and keeps them alive until
// HTTP has stopped accepting requests and existing handlers have returned.
func runApplication(ctx context.Context) error {
	hub := realtime.NewHub()
	publisher := notificationrouter.New(hub)
	llm.LoadCapabilityCache()
	if err := embedding.Restore(); err != nil {
		return fmt.Errorf("restore embedding configuration: %w", err)
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8000"
	}
	srv := &http.Server{Addr: ":" + port, Handler: api.SetupRouter(hub)}
	listener, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		if errors.Is(err, syscall.EADDRINUSE) {
			return startupFailure{startupprotocol.PortConflict, err}
		}
		return fmt.Errorf("listen for HTTP: %w", err)
	}
	defer listener.Close()
	memory.Init(nil)
	experience.Init(nil, publisher)
	jinshu.SetNotificationPublisher(publisher)
	eventqueue.Init()

	// The server signal starts HTTP draining. Background consumers remain
	// available until those requests and Agent runtimes have finished.
	workCtx, cancelWork := context.WithCancel(context.Background())
	defer cancelWork()
	if err := kb.Start(workCtx, config.Get().KBFlatThreshold); err != nil {
		return fmt.Errorf("start knowledge base: %w", err)
	}
	defer kb.Shutdown()
	if ctx.Err() != nil {
		return nil
	}

	var jobs sync.WaitGroup
	defer func() {
		cancelWork()
		jobs.Wait()
	}()
	jobs.Go(func() { memory.Run(workCtx) })
	jobs.Go(func() { embedding.Run(workCtx, kb.EmbeddingStorage{}, publisher) })
	speech.Init()
	speechDone := speech.Start(workCtx)
	jobs.Go(func() { <-speechDone })

	defer experience.Shutdown()
	runtime.Start(publisher)
	defer runtime.Shutdown()

	return serveHTTP(ctx, srv, listener, hub)
}

func serveHTTP(ctx context.Context, srv *http.Server, listener net.Listener, hub realtime.Hub) error {
	if ctx.Err() != nil {
		_ = listener.Close()
		return nil
	}
	requestCtx, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()
	srv.BaseContext = func(net.Listener) context.Context { return requestCtx }
	srv.RegisterOnShutdown(hub.CloseAll)
	handler := srv.Handler
	if handler == nil {
		handler = http.DefaultServeMux
	}
	// Stop admission under the same lock that registers active handlers.
	var requestMu sync.Mutex
	var inFlight sync.WaitGroup
	accepting := true
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestMu.Lock()
		if !accepting {
			requestMu.Unlock()
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		inFlight.Add(1)
		requestMu.Unlock()
		defer inFlight.Done()
		handler.ServeHTTP(w, r)
	})

	served := make(chan error, 1)
	go func() {
		applogger.Info("Server listening", "addr", listener.Addr().String())
		_ = startupprotocol.Write(os.Stderr, startupprotocol.Ready())
		served <- srv.Serve(listener)
	}()
	var serveErr error
	select {
	case serveErr = <-served:
	case <-ctx.Done():
		applogger.Info("Stopping HTTP server")
	}

	requestMu.Lock()
	accepting = false
	requestMu.Unlock()
	drainCtx, stopDrain := context.WithTimeout(context.Background(), httpDrainTimeout)
	err := srv.Shutdown(drainCtx)
	stopDrain()
	if errors.Is(err, context.DeadlineExceeded) {
		applogger.Warn("Canceling requests that exceeded the HTTP shutdown grace period")
		cancelRequests()
		err = srv.Close()
	}
	hub.CloseAll()
	// Close unblocks socket I/O but does not wait for handlers to return.
	inFlight.Wait()
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return fmt.Errorf("serve HTTP: %w", serveErr)
	}
	return err
}
