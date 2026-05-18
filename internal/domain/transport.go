// Package domain: the VPN transport port.
//
// This is the seam between our domain and whatever VPN panel happens to be
// provisioning users. Implementations of TransportClient live in
// internal/transport. The domain MUST stay panel-agnostic: no Marzban-shaped
// types, field names, or vocabulary may leak through this interface.
//
// nodeURL is passed per call rather than being baked into the client, so a
// single implementation can fan out across the entire vpn_nodes fleet.
package domain

import (
	"context"
	"time"
)

// TransportClient is the port through which the domain controls the VPN
// transport layer. All implementations must translate between domain types
// and the external panel's API.
type TransportClient interface {
	// CreateUser provisions a new VPN user on the given node. username must
	// be unique within that node's panel. A zero ExpiresAt means no expiry
	// (the user remains active indefinitely until explicitly disabled).
	// Returns the subscription URL the end-user imports into their VPN client.
	CreateUser(ctx context.Context, nodeURL string, req CreateUserRequest) (subscriptionURL string, err error)

	// UpdateUserExpiry adjusts the expiry of an existing user. A zero
	// expiresAt removes the expiry limit (user becomes unlimited).
	UpdateUserExpiry(ctx context.Context, nodeURL string, username string, expiresAt time.Time) error

	// EnableUser un-suspends a previously disabled user.
	EnableUser(ctx context.Context, nodeURL string, username string) error

	// DisableUser suspends a user without deleting them. Used when a
	// subscription lapses but the account record should be retained
	// (e.g. for re-activation on renewal).
	DisableUser(ctx context.Context, nodeURL string, username string) error

	// DeleteUser removes the user from the panel permanently. Returns
	// ErrNotFound if the user does not exist on the node.
	DeleteUser(ctx context.Context, nodeURL string, username string) error

	// GetUserTraffic returns the total bytes uploaded and downloaded by the
	// user since their last data-limit reset.
	GetUserTraffic(ctx context.Context, nodeURL string, username string) (up, down int64, err error)

	// Ping verifies that the panel at nodeURL is reachable and reports a
	// running engine. Used by the health checker; semantic failures (engine
	// not started, unexpected HTTP status) return descriptive errors, not
	// ErrNotFound.
	Ping(ctx context.Context, nodeURL string) error
}

// CreateUserRequest is the panel-agnostic payload for TransportClient.CreateUser.
type CreateUserRequest struct {
	// Username is the identifier the panel will assign to the new account.
	// Must be unique within the target node.
	Username string

	// ExpiresAt is when the account should stop working. Zero means no expiry.
	ExpiresAt time.Time

	// DataLimitBytes caps total throughput for the account. Zero means unlimited.
	DataLimitBytes int64
}
