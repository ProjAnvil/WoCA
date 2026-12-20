package assembly

import (
	"context"
	"path/filepath"
	"strings"

	lgcheckpoint "github.com/projanvil/langchain-golang/langgraph/checkpoint"
	"github.com/rs/zerolog"

	"github.com/projanvil/woca/engine/agentbuild"
	"github.com/projanvil/woca/engine/settings"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
	"github.com/projanvil/woca/internal/wocadb"
	partnerPostgres "github.com/projanvil/woca/partners/storage/postgres"
	partnerSqlite "github.com/projanvil/woca/partners/storage/sqlite"
)

// openStorageBackends is BuildAgent's storage phase: checkpoint
// persistence and the memoryStore, each with its own postgres connection
// assembled from per-subsystem settings (host/port/db/user rows + a
// password secret — the console never stores a full DSN). A legacy
// postgres_url secret still wins when no per-subsystem host is
// configured, so older deployments keep working unchanged. Every failure
// degrades to a warning (and a nil backend) — the harness always starts.
func openStorageBackends(ctx context.Context, opts agentbuild.Options, dbSettings settings.Settings, st *settingsstore.Store, log zerolog.Logger) lgcheckpoint.Saver {

	// Checkpoint persistence: the partners' savers (the same packages a
	// host imports — one implementation, binaries and embedders on the
	// same code). The legacy in-repo lgcp savers are gone; the
	// "file" backend semantics became "a sqlite database inside the
	// directory" (one checkpoints.db instead of per-thread JSON files).
	var checkpointer lgcheckpoint.Saver
	dir := opts.CheckpointDir
	if dir == "" {
		dir = dbSettings.CheckpointDir
	}
	backend := dbSettings.CheckpointBackend
	if backend == "" {
		backend = settings.CheckpointSQLite
	}
	switch {
	case dir != "":
		if s, err := partnerSqlite.Saver(dir); err == nil {
			checkpointer = s
		} else {
			log.Warn().Err(err).Msg("checkpoint dir backend unavailable")
		}
	case backend == settings.CheckpointFile:
		log.Warn().Msg("checkpoint backend 'file' requires checkpoint-dir; falling back to sqlite")
		if s, err := partnerSqlite.Saver(filepath.Dir(CheckpointsDefaultPath())); err != nil {
			log.Warn().Err(err).Msg("checkpoint sqlite backend unavailable")
		} else {
			checkpointer = s
		}
	case backend == settings.CheckpointPostgres:
		if st != nil {
			if dsn := settings.CheckpointPostgresDSN(dbSettings, st.GetSecret(settings.SecretCheckpointPGPassword)); dsn != "" {
				// The saver's tables live in the lgcp schema (their canonical
				// name "checkpoints" collides with woca's own KV table in
				// public; wocadb pre-creates the schema and its RLS
				// ownership policies).
				// Setup applies the saver's migration chain — wocadb's
				// pre-created tables only carry the base schema, so without
				// this every upstream schema revision would crash at first
				// write.
				if s, err := partnerPostgres.Saver(ctx, dsn); err != nil {
					log.Warn().Err(err).Msg("checkpoint postgres backend unavailable")
				} else {
					checkpointer = s
				}
			}
		}
	case backend == settings.CheckpointSQLite:
		if s, err := partnerSqlite.Saver(filepath.Dir(CheckpointsDefaultPath())); err != nil {
			log.Warn().Err(err).Msg("checkpoint sqlite backend unavailable")
		} else {
			checkpointer = s
		}
	}

	return checkpointer
}

// checkpointsDefaultPath is the default on-disk checkpoint database beside
// the settings database (~/.woca/checkpoints.db).
func CheckpointsDefaultPath() string {
	return filepath.Join(filepath.Dir(wocadb.DefaultPath()), "checkpoints.db")
}

// dsnWithLgcpSchema points a postgres DSN's search_path at the lgcp schema
// (URL and key=value forms both accepted; pgx treats the parameter as a
// runtime param applied to every pooled session).
func dsnWithLgcpSchema(dsn string) string {
	const param = "search_path=lgcp"
	if strings.Contains(dsn, "://") {
		if strings.Contains(dsn, "?") {
			return dsn + "&" + param
		}
		return dsn + "?" + param
	}
	return dsn + " " + param
}
