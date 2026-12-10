// Command hbdh-sim emulates a cabinet monitoring device for testing and
// commissioning the HBDH gateway.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/zoneBen/hbdh/internal/buildinfo"
	"github.com/zoneBen/hbdh/internal/simulator"
)

func main() {
	var (
		target   = flag.String("target", simulator.DefaultBaseURL, "gateway base URL")
		onekey   = flag.String("onekey", simulator.DefaultOneKey, "device onekey")
		cabinets = flag.Int("cabinets", simulator.DefaultCabinets, "number of simulated cabinets (1-99)")
		interval = flag.Duration("interval", simulator.DefaultInterval, "delay between rounds")
		alarm    = flag.Int("alarm", 0, "cabinet number whose smoke sensor reports an alarm (0 disables)")
		baseTemp = flag.Float64("base-temp", 21, "base temperature in Celsius")
		baseHum  = flag.Float64("base-hum", 20, "base humidity percentage")
		jitter   = flag.Float64("jitter", 0.8, "random temperature jitter in Celsius")
		outTemp  = flag.Float64("otemp", 127, "outside/room temperature (127 means missing)")
		once     = flag.Bool("once", false, "send one round and exit")
		version  = flag.Bool("version", false, "print version and exit")
	)
	flag.Parse()

	if *version {
		fmt.Printf("hbdh-sim %s (commit %s, built %s)\n",
			buildinfo.Version, buildinfo.Commit, buildinfo.BuildDate)
		return
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	cfg := simulator.Config{
		BaseURL:  *target,
		OneKey:   *onekey,
		Cabinets: *cabinets,
		Interval: *interval,
		AlarmNum: *alarm,
		BaseTemp: *baseTemp,
		BaseHum:  *baseHum,
		Jitter:   *jitter,
		OutTemp:  *outTemp,
		Logger:   logger,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	if *once {
		err = simulator.RunOnce(ctx, cfg)
	} else {
		err = simulator.Run(ctx, cfg)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "hbdh-sim: %v\n", err)
		os.Exit(1)
	}
}
