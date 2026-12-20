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
	"phone_mon/desktop/internal/version"
)

func writeStderr(format string, args ...any) {
	// Ignore stderr write errors because the process exits immediately after reporting.
	_, _ = fmt.Fprintf(os.Stderr, format, args...)
}

func main() {
	cfgPath := flag.String("config", "/etc/phonemon/config.json", "Path to root-owned PhoneMon config JSON")
	helperMode := flag.Bool("helper", false, "Run internal per-session user helper mode")
	showVersion := flag.Bool("version", false, "Print the agent build version and exit")
	flag.Parse()

	if flag.NArg() > 0 {
		writeStderr("Error: phonemon-agentd accepts no positional arguments.\n")
		os.Exit(2)
	}
	if *showVersion {
		fmt.Println(version.String())
		return
	}

	ctx := context.Background()
	if *helperMode {
		if err := daemon.RunHelper(ctx); err != nil {
			writeStderr("helper exited with error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if err := daemon.Run(ctx, *cfgPath); err != nil {
		writeStderr("phonemon-agentd error: %v\n", err)
		os.Exit(1)
	}
}
