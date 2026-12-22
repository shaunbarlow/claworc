package migrations

import (
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func reconciliationDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func TestReconcileProxyKeys(t *testing.T) {
	for _, mode := range []string{"fresh", "legacy", "partial", "conflict"} {
		t.Run(mode, func(t *testing.T) {
			db := reconciliationDB(t)
			if mode != "fresh" {
				if err := db.AutoMigrate(&reconciliationGatewayKey{}); err != nil {
					t.Fatal(err)
				}
				if err := db.Create(&reconciliationGatewayKey{InstanceID: 1, ProviderID: 2, GatewayKey: "old-key"}).Error; err != nil {
					t.Fatal(err)
				}
			}
			if mode == "partial" || mode == "conflict" {
				if err := db.AutoMigrate(&reconciliationProxyKey{}); err != nil {
					t.Fatal(err)
				}
				key := "old-key"
				if mode == "conflict" {
					key = "different-key"
				}
				if err := db.Create(&reconciliationProxyKey{InstanceID: 1, ProviderID: 2, VirtualKey: key}).Error; err != nil {
					t.Fatal(err)
				}
			}
			err := db.Transaction(func(tx *gorm.DB) error { return reconcileLLMProxyKeys(tx.Migrator(), tx) })
			if mode == "conflict" {
				if err == nil || !db.Migrator().HasTable(&reconciliationGatewayKey{}) {
					t.Fatal("conflict should fail and retain legacy data")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if db.Migrator().HasTable(&reconciliationGatewayKey{}) {
				t.Fatal("legacy table remains")
			}
			if mode != "fresh" {
				var keys []reconciliationProxyKey
				if err := db.Find(&keys).Error; err != nil || len(keys) != 1 || keys[0].VirtualKey != "old-key" {
					t.Fatalf("unexpected keys: %+v, %v", keys, err)
				}
			}
			if err := reconcileLLMProxyKeys(db.Migrator(), db); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReconcileAgentType(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing column", true: "existing column"}[existing], func(t *testing.T) {
			db := reconciliationDB(t)
			schema := "CREATE TABLE instances (id integer primary key"
			if existing {
				schema += ", agent_type text"
			}
			schema += ")"
			if err := db.Exec(schema).Error; err != nil {
				t.Fatal(err)
			}
			if existing {
				if err := db.Exec("INSERT INTO instances (id, agent_type) VALUES (1, NULL), (2, ''), (3, 'hermes')").Error; err != nil {
					t.Fatal(err)
				}
			} else if err := db.Exec("INSERT INTO instances (id) VALUES (1), (2)").Error; err != nil {
				t.Fatal(err)
			}
			if err := reconcileAgentType(db.Migrator(), db); err != nil {
				t.Fatal(err)
			}
			if err := reconcileAgentType(db.Migrator(), db); err != nil {
				t.Fatal(err)
			}
			var rows []struct {
				ID        int
				AgentType string
			}
			if err := db.Table("instances").Order("id").Find(&rows).Error; err != nil {
				t.Fatal(err)
			}
			if len(rows) < 2 || rows[0].AgentType != "openclaw" || rows[1].AgentType != "openclaw" {
				t.Fatalf("bad backfill: %+v", rows)
			}
			if existing && (len(rows) != 3 || rows[2].AgentType != "hermes") {
				t.Fatalf("modified custom type: %+v", rows)
			}
		})
	}
}
