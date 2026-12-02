//go:build unit

package repository

import (
	"context"
	"database/sql"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/enttest"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func newGroupModelRateRulesRepoSQLite(t *testing.T) (*dbent.Client, *sql.DB) {
	t.Helper()

	db, err := sql.Open("sqlite", "file:group_model_rate_rules_repo_test?mode=memory&cache=shared")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)

	drv := entsql.OpenDB(dialect.SQLite, db)
	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(drv)))
	t.Cleanup(func() { _ = client.Close() })

	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS scheduler_outbox (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			event_type TEXT NOT NULL,
			account_id INTEGER,
			group_id INTEGER,
			payload TEXT NOT NULL DEFAULT '{}',
			dedup_key TEXT,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);
		CREATE UNIQUE INDEX IF NOT EXISTS idx_scheduler_outbox_dedup_key
			ON scheduler_outbox(dedup_key) WHERE dedup_key IS NOT NULL;
	`)
	require.NoError(t, err)

	return client, db
}

func TestGroupRepository_ModelRateRulesRoundtrip(t *testing.T) {
	ctx := context.Background()
	client, db := newGroupModelRateRulesRepoSQLite(t)
	repo := NewGroupRepository(client, db)

	rules := []service.GroupModelRateRule{
		{Models: []string{"model-alpha-*", "claude-alpha-4-5"}, Mode: service.GroupModelRateModeFixed, Multiplier: 1.5},
		{Models: []string{"*-beta"}, Mode: service.GroupModelRateModeScale, Multiplier: 2.0},
	}
	group := &service.Group{
		Name:             "group-alpha-repo",
		Platform:         service.PlatformOpenAI,
		Status:           service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard,
		RateMultiplier:   0.5,
		ModelRateRules:   rules,
	}
	require.NoError(t, repo.Create(ctx, group))
	require.Positive(t, group.ID)

	loaded, err := repo.GetByID(ctx, group.ID)
	require.NoError(t, err)
	require.Equal(t, rules, loaded.ModelRateRules)

	lite, err := repo.GetByIDLite(ctx, group.ID)
	require.NoError(t, err)
	require.Equal(t, rules, lite.ModelRateRules)

	updatedRules := []service.GroupModelRateRule{
		{Models: []string{"gpt-5.4"}, Mode: service.GroupModelRateModeFixed, Multiplier: 0},
	}
	loaded.ModelRateRules = updatedRules
	require.NoError(t, repo.Update(ctx, loaded))

	reloaded, err := repo.GetByID(ctx, group.ID)
	require.NoError(t, err)
	require.Equal(t, updatedRules, reloaded.ModelRateRules)

	// Clear rules to empty slice.
	reloaded.ModelRateRules = []service.GroupModelRateRule{}
	require.NoError(t, repo.Update(ctx, reloaded))

	cleared, err := repo.GetByID(ctx, group.ID)
	require.NoError(t, err)
	require.Empty(t, cleared.ModelRateRules)

	// Verify entity-to-service mapping deep-copies ModelRateRules.
	entGroup, err := client.Group.Create().
		SetName("group-alpha-entity").
		SetPlatform(service.PlatformOpenAI).
		SetModelRateRules([]domain.GroupModelRateRule{
			{Models: []string{"*gamma*"}, Mode: domain.GroupModelRateModeScale, Multiplier: 1.25},
		}).
		Save(ctx)
	require.NoError(t, err)
	mapped := groupEntityToService(entGroup)
	require.Len(t, mapped.ModelRateRules, 1)
	mapped.ModelRateRules[0].Models[0] = "mutated"
	require.Equal(t, "*gamma*", entGroup.ModelRateRules[0].Models[0])
}
