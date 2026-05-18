// Package main is the entrypoint for the admin HTTP service. It loads
// configuration, initialises logging, and waits for SIGINT/SIGTERM before
// performing a graceful shutdown.
package main

import (
	"context"
	"os/signal"
	"syscall"

	"github.com/antongavrilov88/vpn-service/pkg/config"
	"github.com/antongavrilov88/vpn-service/pkg/logger"
)

const serviceName = "admin"

func main() {
	cfg := config.MustLoad()
	log := logger.New(cfg.AppEnv).With("service", serviceName)

	log.Info("starting admin")

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	<-ctx.Done()

	log.Info("shutdown signal received, stopping admin")
}
