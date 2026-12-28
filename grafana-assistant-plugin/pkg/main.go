package main

import (
	"os"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/backend/log"

	"github.com/zicode/grafana-assistant-plugin/pkg/plugin"
)

func main() {
	p := plugin.New()

	// Serve the plugin over the Grafana plugin gRPC protocol.
	// The Plugin implements both CallResourceHandler (HTTP-ish /chat, /api/*)
	// and CheckHealthHandler (health checks).
	if err := backend.Serve(backend.ServeOpts{
		CallResourceHandler: p,
		CheckHealthHandler:  p,
	}); err != nil {
		log.DefaultLogger.Error("Failed to serve Grafana Assistant plugin", "error", err)
		os.Exit(1)
	}
}
