// Command hbdh runs the HBDH Modbus gateway.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/zoneBen/hbdh/internal/app"
	"github.com/zoneBen/hbdh/internal/buildinfo"
	"github.com/zoneBen/hbdh/internal/platform"
)

func main() {
	var (
		home     = flag.String("home", "", "application home directory (default /opt/apps/hbdh on Linux, executable directory on Windows)")
		logLevel = flag.String("log-level", "info", "log level: debug, info, warn, error")
		version  = flag.Bool("version", false, "print version and exit")
	)
	flag.Parse()

	if *version {
		fmt.Printf("hbdh %s (commit %s, built %s)\n", buildinfo.Version, buildinfo.Commit, buildinfo.BuildDate)
		return
	}

	opts := app.Options{
		Home:     *home,
		LogLevel: *logLevel,
		Console:  true,
	}

	var err error
	if platform.IsWindowsService() {
		opts.Console = false
		err = platform.RunWindowsService("hbdh", func(ctx context.Context) error {
			return app.Run(ctx, opts)
		})
	} else {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		err = app.Run(ctx, opts)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "hbdh: %v\n", err)
		os.Exit(1)
	}
}
