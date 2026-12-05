package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/GoCastTV/server/internal/api"
	"github.com/GoCastTV/server/internal/remote"
	"github.com/GoCastTV/server/internal/webui"
)

func main() {
	if err := run(); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	var level slog.Level
	if err := level.UnmarshalText([]byte(cmp.Or(os.Getenv("LOG_LEVEL"), "info"))); err != nil {
		return fmt.Errorf("LOG_LEVEL: %w", err)
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))
	cfg := remote.Config{}
	for _, setting := range []struct {
		name     string
		target   *time.Duration
		fallback time.Duration
	}{
		{"PAIRING_TIMEOUT", &cfg.Pairing, 120 * time.Second},
		{"CONNECT_TIMEOUT", &cfg.Connect, 5 * time.Second},
		{"HANDSHAKE_TIMEOUT", &cfg.Handshake, 10 * time.Second},
		{"PROTOCOL_TIMEOUT", &cfg.Protocol, 10 * time.Second},
		{"WRITE_TIMEOUT", &cfg.Write, time.Second},
		{"REMOTE_IDLE_TIMEOUT", &cfg.Idle, 20 * time.Second},
	} {
		value := setting.fallback
		if raw, ok := os.LookupEnv(setting.name); ok {
			parsed, err := time.ParseDuration(raw)
			if err != nil || parsed <= 0 {
				return fmt.Errorf("%s must be a positive duration", setting.name)
			}
			value = parsed
		}
		*setting.target = value
	}
	if raw, ok := os.LookupEnv("ACTION_QUEUE_CAPACITY"); ok {
		capacity, err := strconv.Atoi(raw)
		if err != nil || capacity < 1 || capacity > 1024 {
			return errors.New("ACTION_QUEUE_CAPACITY must be an integer in 1..1024")
		}
		cfg.QueueCapacity = capacity
	}
	if raw, ok := os.LookupEnv("ACTION_TTL"); ok {
		ttl, err := time.ParseDuration(raw)
		if err != nil || ttl < 100*time.Millisecond || ttl > 30*time.Second {
			return errors.New("ACTION_TTL must be a duration in 100ms..30s")
		}
		cfg.ActionTTL = ttl
	}
	addr := cmp.Or(os.Getenv("HTTP_ADDR"), "127.0.0.1:8080")
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("HTTP_ADDR: %w", err)
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return errors.New("HTTP_ADDR requires a port in 1..65535")
	}
	client, err := remote.New(cmp.Or(os.Getenv("DATA_DIR"), "./data"), cfg)
	if err != nil {
		return err
	}
	defer client.Close()
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: webui.New(api.New(client)), ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 40 * time.Second, IdleTimeout: 30 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	slog.Info("HTTP server listening", "addr", listener.Addr())
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		closed := make(chan struct{})
		go func() { client.Close(); close(closed) }()
		err := server.Shutdown(shutdown)
		<-closed
		if err != nil {
			server.Close()
		}
		return err
	}
}
