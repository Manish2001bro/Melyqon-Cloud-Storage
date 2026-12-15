// Command melyqon-core is the desktop engine process ("sidecar") that the
// Melyqon Cloud Storage app starts and talks to over a loopback HTTP API.
//
// On start-up it prints exactly one line of JSON to stdout:
//
//	{"addr":"127.0.0.1:53211","token":"<hex>","version":"1.0.0"}
//
// and then serves until its stdin is closed (the app exiting) or it receives
// SIGINT/SIGTERM. Secrets are only ever passed over the API and kept in RAM.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	_ "github.com/rclone/rclone/backend/all"
	"github.com/rclone/rclone/melyqon/core"
	_ "github.com/rclone/rclone/melyqon/mounts"
)

func main() {
	dataDir := flag.String("data-dir", "", "directory for non-secret app data (required)")
	listen := flag.String("listen", "127.0.0.1:0", "loopback address for the API")
	memMB := flag.Int("memory-limit-mb", 192, "soft memory limit")
	version := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *version {
		fmt.Println(core.Version)
		return
	}
	if *dataDir == "" {
		fmt.Fprintln(os.Stderr, "melyqon-core: -data-dir is required")
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := core.Init(ctx, core.Options{DataDir: *dataDir, MemoryLimitMB: *memMB}); err != nil {
		fmt.Fprintln(os.Stderr, "melyqon-core:", err)
		os.Exit(1)
	}
	srv, err := core.Serve(*listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "melyqon-core:", err)
		os.Exit(1)
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]string{
		"addr": srv.Addr, "token": srv.Token, "version": core.Version,
	})

	// Exit when the parent app goes away (stdin closes) so no orphan keeps
	// a drive mounted.
	go func() { _, _ = io.Copy(io.Discard, os.Stdin); stop() }()

	<-ctx.Done()
	core.Shutdown()
	_ = srv.Close()
}
