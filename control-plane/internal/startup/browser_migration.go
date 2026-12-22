package startup

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/gluk-w/claworc/control-plane/internal/agentshim/openclawnative"
	"github.com/gluk-w/claworc/control-plane/internal/database"
	"github.com/gluk-w/claworc/control-plane/internal/sshproxy"
)

// reconcileLegacyBrowser migrates only the value previously written by the
// fork's browser gate. Other browser configuration is deliberately untouched.
// A false DB flag remains a durable retry marker until every step succeeds.
func reconcileLegacyBrowser(ctx context.Context, agent openclawnative.Instance, clear func() error) error {
	run := func(args ...string) (string, error) {
		out, stderr, code, err := agent.ExecOpenclaw(ctx, args...)
		if err != nil {
			return "", err
		}
		if code != 0 {
			return "", fmt.Errorf("openclaw %s failed (exit %d): %s", strings.Join(args, " "), code, stderr)
		}
		return strings.TrimSpace(out), nil
	}
	value, err := run("config", "get", "browser.enabled", "--json")
	if err != nil {
		return err
	}
	switch value {
	case "false":
		if _, err := run("config", "set", "browser.enabled", "true", "--json"); err != nil {
			return err
		}
		value, err = run("config", "get", "browser.enabled", "--json")
		if err != nil {
			return err
		}
		if value != "true" {
			return fmt.Errorf("browser.enabled verification returned %q", value)
		}
	case "true":
		// Already changed, including a previous attempt interrupted before commit.
	default:
		return fmt.Errorf("unexpected browser.enabled value %q", value)
	}
	// Always restart, including retries after a successful write but failed stop.
	if _, err := run("gateway", "stop", "--force"); err != nil {
		return err
	}
	return clear()
}

// StartLegacyBrowserMigration retries while connected, including instances
// offline at control-plane startup. No connections are initiated solely for
// migration. The DB marker survives process restarts and failed attempts.
func StartLegacyBrowserMigration(ctx context.Context, mgr *sshproxy.SSHManager) {
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			migrateLegacyBrowsers(ctx, mgr)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func migrateLegacyBrowsers(ctx context.Context, mgr *sshproxy.SSHManager) {
	var instances []database.Instance
	if err := database.DB.Where("browser_enabled = ?", false).Find(&instances).Error; err != nil {
		log.Printf("browser migration: listing instances: %v", err)
		return
	}
	for _, inst := range instances {
		if ctx.Err() != nil {
			return
		}
		if inst.EffectiveAgentType() != database.AgentTypeOpenClaw || database.IsLegacyEmbedded(inst.ContainerImage) {
			continue
		}
		client, ok := mgr.GetConnection(inst.ID)
		if !ok {
			continue
		}
		id := inst.ID
		err := reconcileLegacyBrowser(ctx, openclawnative.NewSSHInstance(client), func() error {
			return database.DB.Model(&database.Instance{}).Where("id = ? AND browser_enabled = ?", id, false).Update("browser_enabled", true).Error
		})
		if err != nil {
			log.Printf("browser migration: instance %d: %v", id, err)
		}
	}
}
