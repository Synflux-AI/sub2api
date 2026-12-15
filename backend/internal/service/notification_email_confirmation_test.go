//go:build unit

package service

import (
	"context"
	"errors"
	"html"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type notificationLinkStub struct {
	UserRepository
	request   uuid.UUID
	email     string
	token     string
	body      string
	sendError error
	canceled  string
}

func (stub *notificationLinkStub) Request(_ context.Context, _ int64, email string) (uuid.UUID, string, error) {
	stub.request = uuid.New()
	stub.email = email
	stub.token = strings.Repeat("x", 43)
	return stub.request, stub.token, nil
}
func (stub *notificationLinkStub) CancelNotificationCode(_ context.Context, _ int64, id string) error {
	stub.canceled = id
	return nil
}
func (stub *notificationLinkStub) Confirm(context.Context, uuid.UUID, string) (int64, error) {
	return 0, ErrServiceUnavailable
}
func (stub *notificationLinkStub) SendEmail(_ context.Context, _ string, _ string, body string) error {
	stub.body = body
	return stub.sendError
}

func TestNotificationEmailLinkDelivery(t *testing.T) {
	ctx := t.Context()
	store := &notificationLinkStub{}
	users := NewUserService(store, nil, nil, nil)
	send := func(base string) error {
		return users.RequestNotificationEmail(ctx, 42, " Alice@Example.com ", base, store, &emailCacheStub{})
	}
	for _, base := range []string{"", "http://example.com", "https://user@example.com", "https://example.com/?token=bad"} {
		require.ErrorIs(t, send(base), ErrServiceUnavailable)
		require.Equal(t, uuid.Nil, store.request)
	}
	require.NoError(t, send("https://example.com/"))
	require.Equal(t, "alice@example.com", store.email)
	_, suffix, ok := strings.Cut(store.body, `href="`)
	require.True(t, ok)
	link, _, ok := strings.Cut(suffix, `"`)
	require.True(t, ok)
	parsed, err := url.Parse(html.UnescapeString(link))
	require.NoError(t, err)
	require.Equal(t, "/api/v1/notification-emails/confirm", parsed.Path)
	require.Empty(t, parsed.RawQuery)
	params, err := url.ParseQuery(parsed.Fragment)
	require.NoError(t, err)
	require.Equal(t, store.request.String(), params.Get("request_id"))
	require.Equal(t, store.token, params.Get("token"))
	require.NotContains(t, link, store.email)
	require.Empty(t, store.canceled)
	store.sendError = errors.New("private transport response")
	require.ErrorIs(t, send("https://example.com"), ErrServiceUnavailable)
	require.Equal(t, store.request.String(), store.canceled)
}
