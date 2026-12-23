package migrations

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/pressly/goose/v3"
	"gorm.io/gorm"
)

// Use a frozen schema instead of the fork's Instance model: upstream's v13
// column may not have been integrated yet when this migration first runs.
type reconciliationInstance struct {
	AgentType string `gorm:"default:''"`
}

func (reconciliationInstance) TableName() string { return "instances" }

func init() {
	register(&goose.Migration{Version: 25, Source: "00025_reconcile_agent_type.go",
		UpFnContext: func(ctx context.Context, tx *sql.Tx) error {
			return WithMigrator(ctx, tx, reconcileAgentType)
		},
		DownFnContext: func(context.Context, *sql.Tx) error { return fmt.Errorf("agent type backfill is not reversible") },
	})
}

func reconcileAgentType(m gorm.Migrator, db *gorm.DB) error {
	if !m.HasColumn(&reconciliationInstance{}, "agent_type") {
		if err := m.AddColumn(&reconciliationInstance{}, "AgentType"); err != nil {
			return fmt.Errorf("add agent type: %w", err)
		}
	}
	return db.Model(&reconciliationInstance{}).Where("agent_type IS NULL OR agent_type = ?", "").Update("agent_type", "openclaw").Error
}
