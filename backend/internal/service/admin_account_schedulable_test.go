package service

import "testing"

func TestBuildAccountForCreateSchedulable(t *testing.T) {
	t.Run("defaults to true when nil", func(t *testing.T) {
		acc, err := buildAccountForCreate(&CreateAccountInput{
			Name:        "default-schedulable",
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Credentials: map[string]any{"access_token": "tok"},
		}, nil)
		if err != nil {
			t.Fatalf("buildAccountForCreate error = %v", err)
		}
		if !acc.Schedulable {
			t.Fatalf("Schedulable = false, want true")
		}
	})

	t.Run("honors explicit false", func(t *testing.T) {
		schedulable := false
		acc, err := buildAccountForCreate(&CreateAccountInput{
			Name:        "paused-on-create",
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Credentials: map[string]any{"access_token": "tok"},
			Schedulable: &schedulable,
		}, nil)
		if err != nil {
			t.Fatalf("buildAccountForCreate error = %v", err)
		}
		if acc.Schedulable {
			t.Fatalf("Schedulable = true, want false")
		}
	})

	t.Run("honors explicit true", func(t *testing.T) {
		schedulable := true
		acc, err := buildAccountForCreate(&CreateAccountInput{
			Name:        "enabled-on-create",
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Credentials: map[string]any{"access_token": "tok"},
			Schedulable: &schedulable,
		}, nil)
		if err != nil {
			t.Fatalf("buildAccountForCreate error = %v", err)
		}
		if !acc.Schedulable {
			t.Fatalf("Schedulable = false, want true")
		}
	})
}
