package migrations

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/pressly/goose/v3"
	"gorm.io/gorm"
)

// The upstream v12 slot is already occupied in the fork. Materialize its
// target independently of the upstream model so this migration is safe even
// if it runs before the rest of the upstream feature is integrated.
type reconciliationProxyKey struct {
	ID         uint   `gorm:"primaryKey;autoIncrement"`
	InstanceID uint   `gorm:"not null;uniqueIndex:idx_lpk_inst_prov"`
	ProviderID uint   `gorm:"not null;uniqueIndex:idx_lpk_inst_prov"`
	VirtualKey string `gorm:"not null;uniqueIndex"`
}

func (reconciliationProxyKey) TableName() string { return "llm_proxy_keys" }

type reconciliationGatewayKey struct {
	ID         uint `gorm:"primaryKey;autoIncrement"`
	InstanceID uint
	ProviderID uint
	GatewayKey string
}

func (reconciliationGatewayKey) TableName() string { return "llm_gateway_keys" }

func init() {
	register(&goose.Migration{Version: 24, Source: "00024_reconcile_llm_proxy_keys.go",
		UpFnContext: func(ctx context.Context, tx *sql.Tx) error {
			return WithMigrator(ctx, tx, reconcileLLMProxyKeys)
		},
		DownFnContext: func(context.Context, *sql.Tx) error {
			return fmt.Errorf("LLM proxy key reconciliation is not reversible")
		},
	})
}

func reconcileLLMProxyKeys(m gorm.Migrator, db *gorm.DB) error {
	if !m.HasTable(&reconciliationGatewayKey{}) {
		return nil
	}
	if !m.HasTable(&reconciliationProxyKey{}) {
		if err := m.CreateTable(&reconciliationProxyKey{}); err != nil {
			return fmt.Errorf("create proxy key table: %w", err)
		}
	}
	var legacy []reconciliationGatewayKey
	if err := db.Find(&legacy).Error; err != nil {
		return fmt.Errorf("read legacy proxy keys: %w", err)
	}
	// Validate all conflicts before modifying any data; exact copies are safe to
	// retain, but conflicting keys must never be discarded or overwritten.
	var missing []reconciliationProxyKey
	for _, old := range legacy {
		var matches []reconciliationProxyKey
		if err := db.Where("(instance_id = ? AND provider_id = ?) OR virtual_key = ?", old.InstanceID, old.ProviderID, old.GatewayKey).Find(&matches).Error; err != nil {
			return fmt.Errorf("check proxy key conflicts: %w", err)
		}
		if len(matches) == 0 {
			missing = append(missing, reconciliationProxyKey{InstanceID: old.InstanceID, ProviderID: old.ProviderID, VirtualKey: old.GatewayKey})
			continue
		}
		if len(matches) != 1 || matches[0].InstanceID != old.InstanceID || matches[0].ProviderID != old.ProviderID || matches[0].VirtualKey != old.GatewayKey {
			return fmt.Errorf("conflicting legacy and proxy key records; resolve before migration")
		}
	}
	if len(missing) > 0 {
		if err := db.Create(&missing).Error; err != nil {
			return fmt.Errorf("copy legacy proxy keys: %w", err)
		}
	}
	if err := m.DropTable(&reconciliationGatewayKey{}); err != nil {
		return fmt.Errorf("drop legacy proxy key table: %w", err)
	}
	return nil
}
