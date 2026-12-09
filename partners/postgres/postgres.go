// Package postgres is the official postgres partner for the woca engine:
// the durable checkpoint saver over the langgraph checkpoint postgres
// companion module, with the saver's migration chain applied and its tables
// in the dedicated lgcp schema (the canonical "checkpoints" table name
// collides with woca's own tables in public).
//
// Importing this package links pgx v5 (~+4 MB binary) — the same partner
// rule as sqlite: the engine core stays driver-free.
//
//	eng, _ := engine.New(ctx, ...,
//		engine.WithCheckpointSaver(postgres.Saver(ctx, dsn)),
//	)
package postgres

import (
	"context"
	"strings"

	lgcheckpoint "github.com/projanvil/langchain-golang/langgraph/checkpoint"
	lgcppostgres "github.com/projanvil/langchain-golang/langgraph/checkpoint/postgres"

	"github.com/projanvil/woca/internal/cpserde"
)

// Saver connects to the checkpoint database at dsn (postgres:// URL or
// key=value form) and applies the saver's migrations, then returns the
// durable checkpointer. Resumable interrupts and paused runs survive
// process restarts and are shared by every process pointed at the database.
func Saver(ctx context.Context, dsn string) (lgcheckpoint.Saver, error) {
	s, err := lgcppostgres.NewFromConnString(ctx, withLgcpSchema(dsn), cpserde.NewSerializer())
	if err != nil {
		return nil, err
	}
	if err := s.Setup(ctx); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// withLgcpSchema points a postgres DSN's search_path at the lgcp schema
// (URL and key=value forms both accepted; pgx treats the parameter as a
// runtime param applied to every pooled session).
func withLgcpSchema(dsn string) string {
	const param = "search_path=lgcp"
	if strings.Contains(dsn, "://") {
		if strings.Contains(dsn, "?") {
			return dsn + "&" + param
		}
		return dsn + "?" + param
	}
	if strings.Contains(dsn, "=") {
		return dsn + " " + param
	}
	return dsn
}
