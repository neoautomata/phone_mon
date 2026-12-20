//go:build linux

// Command phonemon-agentd runs the root Linux desktop monitoring daemon and its
// unprivileged per-session user helper (--helper).
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"phone_mon/desktop/internal/linux/daemon"
)

func main() {
	cfgPath := flag.String("config", "/etc/phonemon/config.json", "Path to root-owned PhoneMon config JSON")
	helperMode := flag.Bool("helper", false, "Run internal per-session user helper mode")
	flag.Parse()

	if flag.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "Error: phonemon-agentd accepts no positional arguments.")
		os.Exit(2)
	}

	ctx := context.Background()
	if *helperMode {
		if err := daemon.RunHelper(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "helper exited with error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if err := daemon.Run(ctx, *cfgPath); err != nil {
		fmt.Fprintf(os.Stderr, "phonemon-agentd error: %v\n", err)
		os.Exit(1)
	}
}
