package db

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
)

// maxDefaultConns serves about 5,000 requests per second: the credential,
// model and plan caches absorb most reads. Beyond, put PgBouncer in front.
const maxDefaultConns = 200

// poolSize returns the connections a pool may open. Without an asked size it
// takes at most two fifths of what the server accepts, so the gateway and
// gateway-modal fit together on one server, stock PostgreSQL's 100 included.
func poolSize(ctx context.Context, cfg *pgx.ConnConfig, asked int32) (int32, error) {
	accepted, err := acceptedConns(ctx, cfg)
	if err != nil {
		return 0, err
	}
	if asked > 0 {
		if accepted > 0 && asked > accepted {
			log.Warn().Int32("max_conns", asked).Int32("server_max_connections", accepted).
				Msg("db: the pool may ask for more connections than the server accepts")
		}
		return asked, nil
	}
	return defaultPoolSize(accepted), nil
}

func defaultPoolSize(accepted int32) int32 {
	if accepted <= 0 {
		return maxDefaultConns
	}
	return min(maxDefaultConns, max(1, accepted*2/5))
}

// acceptedConns reads the server's max_connections, 0 when it does not say.
func acceptedConns(ctx context.Context, cfg *pgx.ConnConfig) (int32, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, cfg.Copy())
	if err != nil {
		return 0, fmt.Errorf("db: connect: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var raw string
	if err := conn.QueryRow(ctx, "SHOW max_connections").Scan(&raw); err != nil {
		log.Warn().Err(err).Msg("db: the server does not say how many connections it accepts")
		return 0, nil
	}
	n, err := strconv.ParseInt(raw, 10, 32)
	if err != nil {
		return 0, nil
	}
	return int32(n), nil
}
