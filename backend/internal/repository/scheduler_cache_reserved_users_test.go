package repository

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// 快照 meta 是手工拷字段的，漏拷保留用户名单会让从快照列出的账号对所有人开放。
func TestBuildSchedulerMetadataAccount_KeepsReservedUserIDs(t *testing.T) {
	account := service.Account{ID: 1, Platform: service.PlatformAnthropic, ReservedUserIDs: []int64{101, 102}}
	metadata := buildSchedulerMetadataAccount(account)
	require.Equal(t, []int64{101, 102}, metadata.ReservedUserIDs)

	payload, err := json.Marshal(metadata)
	require.NoError(t, err)
	decoded, err := decodeCachedAccountPayload(string(payload))
	require.NoError(t, err)
	require.Equal(t, []int64{101, 102}, decoded.ReservedUserIDs)

	account.ReservedUserIDs[0] = 999
	require.Equal(t, int64(101), metadata.ReservedUserIDs[0], "meta 必须是独立副本")
}
