package main

import (
	"context"
	"os/signal"
	"syscall"

	"qingqiu-world-server/internal/config"
)

// buildCommit is set by the pure-Go development build helper. Developer data
// automation accepts only a binary built for the checked-out Git commit.
var buildCommit string

func main() {
	loadEnvironment()
	config.Init()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	releaseOnly, cleanup, err := prepareData()
	if err != nil {
		panic(err)
	}
	defer cleanup()
	if releaseOnly || ctx.Err() != nil {
		return
	}
	if err := runApplication(ctx); err != nil {
		panic(err)
	}
}
