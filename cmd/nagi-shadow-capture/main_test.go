package main

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestCaptureCLIRequiresOptInAndLocalDatabase(t *testing.T) {
	args := []string{"-bot", "1", "-group", "2", "-conversation", "6c04348a-b0da-43ff-a168-cbee59dda601", "-sender", "3", "-row", "4"}
	var out bytes.Buffer
	t.Setenv("NAGI_SHADOW_CAPTURE_DSN", "host=127.0.0.1,192.0.2.1 dbname=nagi sslmode=disable")
	if err := run(args, &out, io.Discard); err == nil || !strings.Contains(err.Error(), "requires -enable") {
		t.Fatalf("without opt-in: %v", err)
	}
	if err := run(append(args, "-enable"), &out, io.Discard); err == nil || !strings.Contains(err.Error(), "local PostgreSQL") {
		t.Fatalf("with remote fallback: %v", err)
	}
	if out.Len() != 0 || !localDSN("host=127.0.0.1 dbname=nagi sslmode=disable") || !localDSN("host=/var/run/postgresql dbname=nagi sslmode=disable") {
		t.Fatal("invalid output or local database validation")
	}
}
