// Package app wires the gateway components together and owns the lifecycle.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/zoneBen/hbdh/internal/api"
	"github.com/zoneBen/hbdh/internal/buildinfo"
	"github.com/zoneBen/hbdh/internal/config"
	"github.com/zoneBen/hbdh/internal/gateway"
	"github.com/zoneBen/hbdh/internal/logging"
	"github.com/zoneBen/hbdh/internal/modbus"
	"github.com/zoneBen/hbdh/internal/platform"
	"github.com/zoneBen/hbdh/internal/state"
)

const (
	dataTimeout          = 5 * time.Minute
	sweepInterval        = 5 * time.Second
	reconcilePeriod      = 15 * time.Second
	registerSaveInterval = 5 * time.Minute
	shutdownTimeout      = 10 * time.Second
)

// Options configures a running gateway instance.
type Options struct {
	Home     string
	LogLevel string
	Console  bool
}

// Run starts every subsystem and blocks until ctx is cancelled. It always
// returns after attempting a graceful shutdown.
func Run(ctx context.Context, opts Options) error {
	paths, err := config.ResolvePaths(opts.Home)
	if err != nil {
		return err
	}
	if err := paths.Ensure(); err != nil {
		return fmt.Errorf("prepare application directories: %w", err)
	}

	logger, logWriter, err := logging.New(paths.LogDir, opts.LogLevel, opts.Console)
	if err != nil {
		return err
	}
	defer logWriter.Close()
	slog.SetDefault(logger)

	lock, err := platform.AcquireLock(filepath.Join(paths.DataDir, "hbdh.lock"))
	if err != nil {
		return err
	}
	defer lock.Release()

	cfgManager, warnings, err := config.NewManager(paths.ConfigDir)
	for _, warning := range warnings {
		logger.Warn("configuration recovery", "message", warning)
	}
	if err != nil {
		return err
	}
	cfg := cfgManager.Get()

	stateStore, stateWarnings, err := state.Open(paths.DataDir, logger)
	for _, warning := range stateWarnings {
		logger.Warn("runtime state recovery", "message", warning)
	}
	if err != nil {
		return err
	}

	registerStore, registerSnapshot, registerWarnings, err := state.OpenRegisters(paths.DataDir)
	for _, warning := range registerWarnings {
		logger.Warn("register state recovery", "message", warning)
	}
	if err != nil {
		return err
	}

	engine := gateway.New(cfg, stateStore.Slots(), dataTimeout, logger, stateStore.SetSlot)
	if registerSnapshot != nil {
		restored := engine.RestoreRegisters(*registerSnapshot)
		logger.Info("register state restored",
			"ports", restored,
			"saved_at", registerSnapshot.SavedAt.Format(time.RFC3339),
			"devices", len(registerSnapshot.Devices))
	}
	modbusManager := modbus.NewManager(ctx, engine.Registers, logger)
	httpServer := api.New(api.Options{
		Config:  cfgManager,
		Engine:  engine,
		Modbus:  modbusManager,
		Logger:  logger,
		Version: buildinfo.Version,
	})

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		stateStore.Run(runCtx)
	}()
	go func() {
		defer wg.Done()
		runReconciler(runCtx, engine, modbusManager, logger)
	}()
	go func() {
		defer wg.Done()
		runSweeper(runCtx, engine)
	}()
	go func() {
		defer wg.Done()
		runRegisterSaver(runCtx, engine, registerStore, logger)
	}()

	modbusManager.Reconcile(engine.PortNumbers())
	if err := httpServer.Start(runCtx, cfg.ListenPort); err != nil {
		cancel()
		wg.Wait()
		modbusManager.Stop()
		return err
	}

	logger.Info("gateway started",
		"version", buildinfo.Version,
		"home", paths.Home,
		"listen_port", cfg.ListenPort,
		"port_offset", cfg.PortOffset,
		"mappings", len(cfg.Mappings),
		"modbus_ports", len(engine.PortNumbers()))

	<-runCtx.Done()
	cancel()
	wg.Wait()

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer shutdownCancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		logger.Warn("http shutdown did not complete cleanly", "error", err)
	}
	modbusManager.Stop()
	if err := stateStore.Save(); err != nil {
		logger.Warn("failed to flush runtime state", "error", err)
	}
	logger.Info("gateway stopped")
	return nil
}

func runReconciler(ctx context.Context, engine *gateway.Engine, manager *modbus.Manager, logger *slog.Logger) {
	ticker := time.NewTicker(reconcilePeriod)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-engine.Changed():
			manager.Reconcile(engine.PortNumbers())
		case <-ticker.C:
			manager.Reconcile(engine.PortNumbers())
		}
	}
}

func runSweeper(ctx context.Context, engine *gateway.Engine) {
	ticker := time.NewTicker(sweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			engine.Sweep(now)
		}
	}
}

func runRegisterSaver(ctx context.Context, engine *gateway.Engine, store *state.RegisterStore, logger *slog.Logger) {
	ticker := time.NewTicker(registerSaveInterval)
	defer ticker.Stop()
	save := func() {
		snapshot := engine.ExportRegisters()
		if err := store.Save(snapshot); err != nil {
			logger.Warn("failed to persist register state", "error", err)
			return
		}
		logger.Debug("register state persisted",
			"ports", len(snapshot.Ports),
			"devices", len(snapshot.Devices),
			"saved_at", snapshot.SavedAt.Format(time.RFC3339))
	}
	for {
		select {
		case <-ctx.Done():
			save()
			return
		case <-ticker.C:
			save()
		}
	}
}
