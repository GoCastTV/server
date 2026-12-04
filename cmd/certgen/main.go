package main

import (
	"cmp"
	"flag"
	"log/slog"
	"os"

	"github.com/lucasmenendez/gocast-tv/internal/identity"
)

func main() {
	dataDir := flag.String("data-dir", cmp.Or(os.Getenv("DATA_DIR"), "./data"), "persistent data directory")
	flag.Parse()
	if flag.NArg() != 0 {
		slog.Error("unexpected positional arguments")
		os.Exit(2)
	}
	_, created, err := identity.Ensure(*dataDir)
	if err != nil {
		slog.Error("identity initialization failed", "error", err)
		os.Exit(1)
	}
	if created {
		slog.Info("client identity generated")
	} else {
		slog.Info("existing client identity validated")
	}
}
