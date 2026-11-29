//go:build !unix

package main

import (
	"context"
	"log/slog"

	"github.com/ketanip/telltale/internal/modules/ops/backup"
	"github.com/ketanip/telltale/internal/platform/tlsx"
)

// handleSignals does nothing where SIGHUP and SIGUSR1 do not exist; certificate files are still watched.
func handleSignals(context.Context, *slog.Logger, *tlsx.Setup, *backup.Service) {}
