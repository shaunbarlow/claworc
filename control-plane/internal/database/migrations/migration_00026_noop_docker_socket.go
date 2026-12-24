package migrations

import (
	"context"
	"database/sql"

	"github.com/pressly/goose/v3"
)

// The additive instance column is installed by AutoMigrateAll on startup.
func init() {
	register(&goose.Migration{Version: 26, Source: "00026_noop_docker_socket.go",
		UpFnContext:   func(context.Context, *sql.Tx) error { return nil },
		DownFnContext: func(context.Context, *sql.Tx) error { return nil },
	})
}
