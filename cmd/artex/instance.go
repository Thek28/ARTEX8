package main

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Autumn-27/artex/config"
	"github.com/jackc/pgx/v5"
)

// instanceKey names the state a running ARTEX process owns. Two processes that
// resolve to the same key must never run at the same time: each startup resets
// stale 'running' intents to 'open' (restoreTaskRuntimes → ResetRunningIntents),
// so a duplicate instance silently steals the live instance's work.
//
// The key is the PostgreSQL database whenever one is configured, because that
// is the actual shared state — a second copy of the binary in another directory,
// or with another -data flag, still corrupts the same database. Only when no
// database can be resolved does it fall back to the data directory.
func instanceKey(dataDir string) string {
	if dsn, _, err := config.PostgresDSN(); err == nil && strings.TrimSpace(dsn) != "" {
		if cfg, err := pgx.ParseConfig(dsn); err == nil {
			// Host/port/database without credentials: the mutex name is visible to
			// other local users, and the password is irrelevant to identity.
			return "pg:" + cfg.Host + ":" + strconv.Itoa(int(cfg.Port)) + "/" + cfg.Database
		}
		// Unparseable DSN (non-standard form): hash it so the raw credentials
		// never end up in a lock name, while identical DSNs still collide.
		sum := sha256.Sum256([]byte(dsn))
		return "pg:" + hex.EncodeToString(sum[:12])
	}
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		abs = dataDir
	}
	return "data:" + abs
}
