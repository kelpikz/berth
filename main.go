package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"berth/internal/config"
	"berth/internal/deploy"
	"berth/internal/server"
)

// loadConfig also returns the address to listen on. The -listen override is not
// put in cfg, because Berth saves cfg to disk when the user edits a project.
func loadConfig(path, listenOverride string) (cfg config.Config, listen string, created bool, err error) {
	cfg, created, err = config.LoadOrInit(path)
	listen = cfg.Listen
	if listenOverride != "" {
		listen = listenOverride
	}
	return cfg, listen, created, err
}

func main() {
	cfgPath := flag.String("config", "config.json", "path to berth JSON config file (created automatically if missing)")
	listenOverride := flag.String("listen", "", "override listen address (e.g. 127.0.0.1:9090)")
	flag.Parse()

	cfg, listen, created, err := loadConfig(*cfgPath, *listenOverride)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	if created {
		log.Printf("created starter config at %s (add projects from the web UI)", *cfgPath)
	}

	mgr, err := deploy.NewManager(cfg.DataDir, cfg.Cleanup)
	if err != nil {
		log.Fatalf("init deploy manager: %v", err)
	}

	srv := server.New(cfg, *cfgPath, mgr)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	srv.StartBackground(ctx)

	httpSrv := &http.Server{
		Addr:              listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	log.Printf("berth listening on http://%s (apps=%d, poll=%s, health=%s)",
		listen, len(cfg.Apps), cfg.PollInterval(), cfg.HealthInterval())
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("http server: %v", err)
	}
}
