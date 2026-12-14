package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/HappyLadySauceM/Nagi/internal/nagimcp"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := nagimcp.RunStdio(ctx, os.Getenv(nagimcp.URLEnv), os.Getenv(nagimcp.TokenEnv)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
