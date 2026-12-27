// Command dlish downloads web video with yt-dlp and files it by rules.
// This file only parses the command line; wiring lives in internal/app.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/jclement/dlish/internal/api"
	"github.com/jclement/dlish/internal/app"
)

// version is set by the release build through -ldflags.
var version = "dev"

const usage = `usage: dlish <command>

  serve           run the server
  reset-password  set a new password if you are locked out
  version         print the version

Settings come from the environment: DLISH_ADDR, DLISH_CONFIG_DIR and DLISH_MEDIA_DIR.`

func main() {
	command := ""
	if len(os.Args) == 2 {
		command = os.Args[1]
	}
	// A second signal ends dlish at once, because stop restores the default.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop)
	if err := run(ctx, command); err != nil {
		fmt.Fprintln(os.Stderr, "dlish:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, command string) error {
	switch command {
	case "version":
		fmt.Println("dlish", version)
		return nil
	case "serve", "reset-password":
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	cfg, err := app.ReadConfig(os.Getenv)
	if err != nil {
		return err
	}
	if command == "reset-password" {
		return app.ResetPassword(ctx, cfg, os.Stdin, os.Stdout)
	}
	return app.Serve(ctx, cfg, version, api.Placeholder(), nil)
}
