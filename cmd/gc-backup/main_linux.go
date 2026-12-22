// Command gc-backup makes and restores encrypted backups on an external drive.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/GoreeCloud/backup/internal/app"
)

func main() {
	syscall.Umask(0o077)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runtime := fmt.Sprintf("/run/user/%d", os.Getuid())
	code := app.New(os.Stdout, os.Stderr, runtime).Run(ctx, os.Args[1:])
	stop()
	os.Exit(code)
}
