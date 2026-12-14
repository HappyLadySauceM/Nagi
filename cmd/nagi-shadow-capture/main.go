package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"

	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	"github.com/HappyLadySauceM/Nagi/internal/intent/shadowcapture"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
	"github.com/jackc/pgx/v5"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, out, stderr io.Writer) error {
	flags := flag.NewFlagSet("nagi-shadow-capture", flag.ContinueOnError)
	flags.SetOutput(stderr)
	source := intentinfra.RelationShadowSource{Kind: "group"}
	enable := flags.Bool("enable", false, "explicitly authorize the specified group for this capture")
	flags.Int64Var(&source.BotID, "bot", 0, "bot account ID")
	flags.Int64Var(&source.TargetID, "group", 0, "exact group ID")
	flags.StringVar(&source.ConversationID, "conversation", "", "conversation UUID")
	flags.Int64Var(&source.OwnerSenderID, "sender", 0, "trigger sender ID")
	flags.Int64Var(&source.CurrentMessageRowID, "row", 0, "persisted inbound message row ID")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if !*enable || flags.NArg() != 0 || source.BotID <= 0 || source.TargetID <= 0 || source.ConversationID == "" || source.OwnerSenderID <= 0 || source.CurrentMessageRowID <= 0 {
		return errors.New("capture requires -enable, -bot, -group, -conversation, -sender, and -row")
	}
	dsn := os.Getenv("NAGI_SHADOW_CAPTURE_DSN")
	if dsn == "" || !localDSN(dsn) {
		return errors.New("set NAGI_SHADOW_CAPTURE_DSN to a local PostgreSQL socket or loopback address")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pool, err := db.Connect(ctx, dsn, 1)
	if err != nil {
		return errors.New("could not open local PostgreSQL for capture")
	}
	defer pool.Close()
	repo, _ := intentinfra.NewDecisionsRepo(pool)
	input, err := shadowcapture.Capture(ctx, repo, source)
	if err != nil {
		if errors.Is(err, intentinfra.ErrRelationShadowStale) || errors.Is(err, intentinfra.ErrRelationShadowUnavailable) {
			return err
		}
		return errors.New("could not read relation shadow source")
	}
	return json.NewEncoder(out).Encode(input)
}

func localDSN(dsn string) bool {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil || !localHost(cfg.Host) {
		return false
	}
	for _, fallback := range cfg.Fallbacks {
		if !localHost(fallback.Host) {
			return false
		}
	}
	return true
}

func localHost(host string) bool {
	return filepath.IsAbs(host) || net.ParseIP(host).IsLoopback()
}
