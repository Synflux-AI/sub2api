//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func withTempUnschedDisabledForTest(t *testing.T, disabled bool) {
	t.Helper()
	prev := tempUnschedDisabledResolver.Load()
	SetTempUnschedDisabledResolver(func(context.Context) bool { return disabled })
	t.Cleanup(func() {
		if prevFn, ok := prev.(func(context.Context) bool); ok && prevFn != nil {
			tempUnschedDisabledResolver.Store(prevFn)
			return
		}
		tempUnschedDisabledResolver.Store(func(context.Context) bool { return false })
	})
}

func TestTempUnschedDisabledSkip(t *testing.T) {
	t.Run("switch enabled skips only anthropic openai gemini", func(t *testing.T) {
		withTempUnschedDisabledForTest(t, true)
		cases := []struct {
			platform string
			want     bool
		}{
			{platform: PlatformAnthropic, want: true},
			{platform: PlatformOpenAI, want: true},
			{platform: PlatformGemini, want: true},
			{platform: PlatformAntigravity, want: false},
			{platform: PlatformGrok, want: false},
			{platform: "", want: false},
			{platform: "unknown", want: false},
		}
		for _, tc := range cases {
			t.Run("platform="+tc.platform, func(t *testing.T) {
				got := tempUnschedDisabledSkip(context.Background(), tc.platform, 1001, "test_source")
				require.Equal(t, tc.want, got)
			})
		}
	})

	t.Run("switch disabled skips no platform", func(t *testing.T) {
		withTempUnschedDisabledForTest(t, false)
		for _, platform := range []string{
			PlatformAnthropic,
			PlatformOpenAI,
			PlatformGemini,
			PlatformAntigravity,
			PlatformGrok,
		} {
			require.False(t, tempUnschedDisabledSkip(context.Background(), platform, 1001, "test_source"), platform)
		}
	})
}
