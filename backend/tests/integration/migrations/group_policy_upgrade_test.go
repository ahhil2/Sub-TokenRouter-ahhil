//go:build integration

package migrations_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/migrations"
)

// TestGroupPolicyUpgradeFromFork051 applies the release migration sequence to
// the preceding fork schema with an existing forced group and global policies.
// A second application must retain an administrator's subsequent tier choice.
func TestGroupPolicyUpgradeFromFork051(t *testing.T) {
	tx := historicalTx(t, "330_")
	ctx := t.Context()
	_, err := tx.ExecContext(ctx, `INSERT INTO groups(id,name,openai_fast_policy) VALUES
		(905201,'standard fixture','follow_request'), (905202,'forced fixture','force_ultrafast');
		INSERT INTO settings(key,value) VALUES ('openai_fast_policy_settings','{}'),
		('beta_policy_settings','{}'), ('fork_052_fixture','retained') ON CONFLICT (key) DO UPDATE SET value=excluded.value`)
	require.NoError(t, err)
	files := []string{"330_add_skip_sla_to_error_passthrough.sql", "331_group_openai_fast_tiers.sql", "332_pricing_ultrafast_replace_flex.sql", "333_group_anthropic_policy_remove_global_tier_policies.sql", "334_usage_group_model_metrics_hourly.sql"}
	for pass := range 2 {
		for _, file := range files {
			sql, err := migrations.FS.ReadFile(file)
			require.NoError(t, err)
			_, err = tx.ExecContext(ctx, string(sql))
			require.NoError(t, err, file)
		}
		var correct bool
		err := tx.QueryRowContext(ctx, `SELECT openai_fast_allowed_tiers='["priority"]'::jsonb AND openai_fast_disallowed_action='downgrade' AND anthropic_fast_policy='filter' AND anthropic_context_1m_policy='pass' FROM groups WHERE id=905201`).Scan(&correct)
		require.NoError(t, err)
		require.True(t, correct)
		err = tx.QueryRowContext(ctx, `SELECT openai_fast_allowed_tiers='["priority","ultrafast"]'::jsonb FROM groups WHERE id=905202`).Scan(&correct)
		require.NoError(t, err)
		require.Equal(t, pass == 0, correct)
		_, err = tx.ExecContext(ctx, `UPDATE groups SET openai_fast_allowed_tiers='["ultrafast"]' WHERE id=905202`)
		require.NoError(t, err)
	}
	var valid bool
	err = tx.QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT 1 FROM settings WHERE key IN ('openai_fast_policy_settings','beta_policy_settings'))
		AND EXISTS (SELECT 1 FROM settings WHERE key='fork_052_fixture' AND value='retained')
		AND to_regclass('usage_group_model_metrics_hourly') IS NOT NULL
		AND EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name='pricing_config_model_pricing' AND column_name='ultrafast_multiplier')
		AND NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name='pricing_config_model_pricing' AND column_name='flex_multiplier')`).Scan(&valid)
	require.NoError(t, err)
	require.True(t, valid)
}
