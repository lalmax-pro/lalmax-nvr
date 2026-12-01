package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/otaupdate"
	"github.com/lalmax-pro/lalmax-nvr/internal/upgrade"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		slog.Error("independent updater failed", "error", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 1 && (args[0] == "--version" || args[0] == "version") {
		fmt.Printf("lalmax-nvr-updater protocol %d (%s/%s)\n", upgrade.UpdaterProtocol, runtime.GOOS, runtime.GOARCH)
		return nil
	}
	if len(args) == 0 {
		return errors.New("usage: lalmax-nvr-updater serve|recover|retry-recovery|check-start|status [--config path]")
	}
	switch args[0] {
	case "serve", "recover", "retry-recovery", "check-start", "status":
	default:
		return errors.New("unknown updater command")
	}
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		return errors.New("the independent updater is supported on Linux amd64 and arm64")
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	configPath := flags.String("config", otaupdate.DefaultLinuxConfig, "root-owned updater configuration")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected updater arguments")
	}
	cfg, err := otaupdate.LoadLinuxConfig(*configPath)
	if err != nil {
		return err
	}
	keys, err := upgrade.TrustedPublicKeys()
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		return errors.New("the independent updater has no built-in release trust roots")
	}
	service := otaupdate.NewLinuxService(cfg)
	updater, err := otaupdate.New(cfg.Paths(), service, runtime.GOARCH, keys)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	switch args[0] {
	case "serve":
		return serve(ctx, cfg, updater, service)
	case "recover":
		if err := service.ConfirmStopped(ctx); err != nil {
			return err
		}
		return updater.RecoverBeforeStart(ctx)
	case "retry-recovery":
		if err := service.ConfirmStopped(ctx); err != nil {
			return err
		}
		return updater.RecoverManuallyBeforeStart(ctx)
	case "check-start":
		return updater.CheckStart()
	case "status":
		status, err := updater.Status()
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(status)
	default:
		panic("validated updater command")
	}
}

func serve(ctx context.Context, cfg otaupdate.LinuxConfig, updater *otaupdate.Updater, service *otaupdate.LinuxService) error {
	server, listener, err := otaupdate.ListenControl(cfg, updater, service)
	if err != nil {
		return err
	}
	defer listener.Close()
	workerCtx, stopWorker := context.WithCancel(ctx)
	defer stopWorker()
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		runWorker(workerCtx, updater)
	}()
	slog.Info("independent updater listening", "socket", cfg.Socket, "unit", cfg.Unit)

	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	select {
	case <-ctx.Done():
	case err := <-served:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}

	stopWorker()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = server.Shutdown(shutdownCtx)
	select {
	case <-workerDone:
	case <-time.After(80 * time.Second):
		return errors.New("updater worker shutdown timed out; the supervisor must resume the journal")
	}
	return nil
}

func runWorker(ctx context.Context, updater *otaupdate.Updater) {
	if err := updater.RecoverLive(ctx); err != nil {
		slog.Error("independent OTA recovery", "error", err)
	}
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := updater.RunPending(ctx); err != nil {
				slog.Error("independent OTA task", "error", err)
			}
		}
	}
}
