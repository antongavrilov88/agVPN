// Package mocks: TransportClient test double.
//
// Unlike the repository mocks (which return zero values when an Fn is
// unset), this mock panics on unmocked methods. Outbound side-effects on
// VPN nodes are too consequential to silently no-op when a test forgets to
// stub them — panicking forces tests to be explicit about what they expect
// the SUT to call.
package mocks

import (
	"context"
	"fmt"
	"time"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// TransportClientMock is a hand-written mock of domain.TransportClient.
// Each method delegates to its <Method>Fn field; if that field is nil the
// method panics, naming itself so the test author can see which Fn to set.
type TransportClientMock struct {
	CreateUserFn       func(ctx context.Context, nodeURL string, req domain.CreateUserRequest) (string, error)
	UpdateUserExpiryFn func(ctx context.Context, nodeURL, username string, expiresAt time.Time) error
	EnableUserFn       func(ctx context.Context, nodeURL, username string) error
	DisableUserFn      func(ctx context.Context, nodeURL, username string) error
	DeleteUserFn       func(ctx context.Context, nodeURL, username string) error
	GetUserTrafficFn   func(ctx context.Context, nodeURL, username string) (int64, int64, error)
	PingFn             func(ctx context.Context, nodeURL string) error
}

var _ domain.TransportClient = (*TransportClientMock)(nil)

// CreateUser invokes CreateUserFn or panics if unset.
func (m *TransportClientMock) CreateUser(ctx context.Context, nodeURL string, req domain.CreateUserRequest) (string, error) {
	if m.CreateUserFn == nil {
		panic(unsetFn("CreateUser"))
	}
	return m.CreateUserFn(ctx, nodeURL, req)
}

// UpdateUserExpiry invokes UpdateUserExpiryFn or panics if unset.
func (m *TransportClientMock) UpdateUserExpiry(ctx context.Context, nodeURL, username string, expiresAt time.Time) error {
	if m.UpdateUserExpiryFn == nil {
		panic(unsetFn("UpdateUserExpiry"))
	}
	return m.UpdateUserExpiryFn(ctx, nodeURL, username, expiresAt)
}

// EnableUser invokes EnableUserFn or panics if unset.
func (m *TransportClientMock) EnableUser(ctx context.Context, nodeURL, username string) error {
	if m.EnableUserFn == nil {
		panic(unsetFn("EnableUser"))
	}
	return m.EnableUserFn(ctx, nodeURL, username)
}

// DisableUser invokes DisableUserFn or panics if unset.
func (m *TransportClientMock) DisableUser(ctx context.Context, nodeURL, username string) error {
	if m.DisableUserFn == nil {
		panic(unsetFn("DisableUser"))
	}
	return m.DisableUserFn(ctx, nodeURL, username)
}

// DeleteUser invokes DeleteUserFn or panics if unset.
func (m *TransportClientMock) DeleteUser(ctx context.Context, nodeURL, username string) error {
	if m.DeleteUserFn == nil {
		panic(unsetFn("DeleteUser"))
	}
	return m.DeleteUserFn(ctx, nodeURL, username)
}

// GetUserTraffic invokes GetUserTrafficFn or panics if unset.
func (m *TransportClientMock) GetUserTraffic(ctx context.Context, nodeURL, username string) (int64, int64, error) {
	if m.GetUserTrafficFn == nil {
		panic(unsetFn("GetUserTraffic"))
	}
	return m.GetUserTrafficFn(ctx, nodeURL, username)
}

// Ping invokes PingFn or panics if unset.
func (m *TransportClientMock) Ping(ctx context.Context, nodeURL string) error {
	if m.PingFn == nil {
		panic(unsetFn("Ping"))
	}
	return m.PingFn(ctx, nodeURL)
}

func unsetFn(method string) string {
	return fmt.Sprintf("mocks.TransportClientMock.%s called but %sFn is nil — set it in your test", method, method)
}
