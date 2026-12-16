package repository

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestRemoveModerationGroup(t *testing.T) {
	for _, tc := range []struct{ before, after string }{
		{`{"all_groups":true,"group_ids":[8],"scope_rules":[{"all_groups":false,"group_ids":[7]}]}`,
			`{"all_groups":false,"group_ids":[],"scope_rules":[]}`},
		{`{"scope_rules":[{"all_groups":false,"group_ids":[7,8],"name":"keep"},{"all_groups":false,"group_ids":[7]},{"group_ids":[7]}],"future":1234567890123456789}`,
			`{"scope_rules":[{"all_groups":false,"group_ids":[8],"name":"keep"},{"group_ids":[]}],"future":1234567890123456789}`},
	} {
		got, changed := removeModerationGroup(tc.before, 7)
		require.True(t, changed)
		require.JSONEq(t, tc.after, got)
		_, changed = removeModerationGroup(got, 7)
		require.False(t, changed)
	}
}
