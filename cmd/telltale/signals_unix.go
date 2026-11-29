//go:build unix

package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ketanip/telltale/internal/modules/ops/backup"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/tlsx"
)

// handleSignals reacts, until ctx is done, to:
//
//	SIGHUP  (systemctl reload telltale)  re-read the manual TLS certificate
//	SIGUSR1 (telltale backup now)        write a backup snapshot now
func handleSignals(ctx context.Context, log *slog.Logger, t *tlsx.Setup, bk *backup.Service) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGHUP, syscall.SIGUSR1)
	go func() {
		defer signal.Stop(ch)
		for {
			select {
			case <-ctx.Done():
				return
			case s := <-ch:
				switch s {
				case syscall.SIGHUP:
					if t.Mode == config.TLSManual {
						_ = t.Reload()
					} else {
						log.Info("SIGHUP: nothing to reload (certificates are reloaded only in server.tls.mode manual; other settings need a restart)")
					}
				case syscall.SIGUSR1:
					if bk == nil {
						log.Warn("SIGUSR1: backups are off")
						continue
					}
					sctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
					if _, err := bk.SnapshotNow(sctx); err != nil {
						log.Error("backup snapshot failed", "err", err)
					}
					cancel()
				}
			}
		}
	}()
}
