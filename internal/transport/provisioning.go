// Package transport: ProvisioningService — the orchestration seam between
// the VPN panel (TransportClient) and the persistence layer
// (VPNNodeRepository + VPNAccountRepository).
//
// This is the ONLY type in the codebase that depends on both a domain
// repository and the TransportClient. Keeping that combination here means
// the rest of the service layer never has to learn what a Marzban panel is —
// it asks ProvisioningService for "set this user up" and gets back the
// subscription URLs the bot hands to the end user.
package transport

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// ProvisioningService fans VPN account operations out across the healthy
// node fleet. Partial success is treated as success on writes (one bad node
// shouldn't deny service) and best-effort on disable/extend (the DB-side
// state stays authoritative).
type ProvisioningService struct {
	nodes     domain.VPNNodeRepository
	accounts  domain.VPNAccountRepository
	transport domain.TransportClient
	logger    zerolog.Logger
}

// NewProvisioningService wires ProvisioningService. The transactor was
// intentionally omitted — ProvisionUser's partial-success semantics make a
// surrounding transaction the wrong tool (one node failure would either
// fail the whole call or commit an inconsistent state).
func NewProvisioningService(
	nodes domain.VPNNodeRepository,
	accounts domain.VPNAccountRepository,
	transport domain.TransportClient,
	logger zerolog.Logger,
) *ProvisioningService {
	return &ProvisioningService{
		nodes:     nodes,
		accounts:  accounts,
		transport: transport,
		logger:    logger.With().Str("component", "provisioning").Logger(),
	}
}

// ProvisionUser creates a Marzban account on every active, healthy node
// and persists a VPNAccount row for each successful provision. Returns
// ErrNoActiveNode when no healthy node exists. If any node fails, the
// error is logged and we continue; the call only returns an error when
// EVERY node failed.
func (s *ProvisioningService) ProvisionUser(
	ctx context.Context,
	userID uuid.UUID,
	expiresAt time.Time,
) ([]*domain.VPNAccount, error) {
	nodes, err := s.nodes.ListActive(ctx)
	if err != nil {
		return nil, fmt.Errorf("provisioning: list active nodes: %w", err)
	}

	healthy := nodes[:0]
	for _, n := range nodes {
		if n.HealthStatus == domain.HealthStatusHealthy {
			healthy = append(healthy, n)
		}
	}
	if len(healthy) == 0 {
		return nil, domain.ErrNoActiveNode
	}

	username := marzbanUsername(userID)
	var provisioned []*domain.VPNAccount
	var lastErr error

	for _, node := range healthy {
		subURL, err := s.transport.CreateUser(ctx, node.MarzbanURL, domain.CreateUserRequest{
			Username:  username,
			ExpiresAt: expiresAt,
		})
		if err != nil {
			s.logger.Warn().
				Err(err).
				Str("node", node.Name).
				Str("node_id", node.ID.String()).
				Msg("create user on node failed")
			lastErr = err
			continue
		}

		acct := &domain.VPNAccount{
			UserID:          userID,
			NodeID:          node.ID,
			MarzbanUsername: username,
			SubscriptionURL: subURL,
			IsActive:        true,
		}
		if err := s.accounts.Create(ctx, acct); err != nil {
			s.logger.Warn().
				Err(err).
				Str("node", node.Name).
				Msg("persist vpn account failed after panel create")
			lastErr = err
			continue
		}
		provisioned = append(provisioned, acct)
	}

	if len(provisioned) == 0 {
		return nil, fmt.Errorf("provisioning: all %d nodes failed: %w", len(healthy), lastErr)
	}
	return provisioned, nil
}

// DeprovisionUser disables every active account for the user across the
// fleet. Transport-layer failures are logged and skipped — the DB-side
// DeactivateByUserID always runs so the local view stays consistent even
// if a node is unreachable. The recovery job will reconcile on next pass.
func (s *ProvisioningService) DeprovisionUser(ctx context.Context, userID uuid.UUID) error {
	accounts, err := s.accounts.GetByUserID(ctx, userID)
	if err != nil {
		return fmt.Errorf("provisioning: list accounts for deprovision: %w", err)
	}

	for _, acct := range accounts {
		if !acct.IsActive {
			continue
		}
		nodeURL, err := s.nodeURL(ctx, acct.NodeID)
		if err != nil {
			s.logger.Warn().Err(err).Str("node_id", acct.NodeID.String()).Msg("resolve node for disable")
			continue
		}
		if err := s.transport.DisableUser(ctx, nodeURL, acct.MarzbanUsername); err != nil {
			s.logger.Warn().Err(err).Str("username", acct.MarzbanUsername).Msg("disable user on panel")
			continue
		}
	}

	if err := s.accounts.DeactivateByUserID(ctx, userID); err != nil {
		return fmt.Errorf("provisioning: deactivate accounts: %w", err)
	}
	return nil
}

// ExtendUser updates the expiry on every active account for the user.
// Failures are logged per node and skipped — the subscription record is
// the source of truth for "how long is access valid", and the worker can
// re-push expiry on the next reconciliation.
func (s *ProvisioningService) ExtendUser(
	ctx context.Context,
	userID uuid.UUID,
	newExpiresAt time.Time,
) error {
	accounts, err := s.accounts.GetByUserID(ctx, userID)
	if err != nil {
		return fmt.Errorf("provisioning: list accounts for extend: %w", err)
	}
	for _, acct := range accounts {
		if !acct.IsActive {
			continue
		}
		nodeURL, err := s.nodeURL(ctx, acct.NodeID)
		if err != nil {
			s.logger.Warn().Err(err).Str("node_id", acct.NodeID.String()).Msg("resolve node for extend")
			continue
		}
		if err := s.transport.UpdateUserExpiry(ctx, nodeURL, acct.MarzbanUsername, newExpiresAt); err != nil {
			s.logger.Warn().Err(err).Str("username", acct.MarzbanUsername).Msg("update expiry on panel")
			continue
		}
	}
	return nil
}

// PingNode probes a Marzban panel for reachability via TransportClient.Ping.
//
// This wrapper exists solely so callers outside this package — the admin API
// "add node" handler and the health-checker worker — can drive a Ping without
// holding domain.TransportClient directly. That preserves the AGENTS.md
// invariant: ProvisioningService is the only type holding both a domain
// repository AND the TransportClient. Adding the Ping seam here keeps the
// transport blast radius bounded to this one file.
func (s *ProvisioningService) PingNode(ctx context.Context, marzbanURL string) error {
	if err := s.transport.Ping(ctx, marzbanURL); err != nil {
		return fmt.Errorf("provisioning: ping node: %w", err)
	}
	return nil
}

// GetSubscriptionURLs returns the subscription URLs for every active
// account the user owns. These are the URLs the end user pastes into
// their VPN client (v2rayNG, Hiddify, etc.). Returns an empty slice if
// the user has no active accounts — callers should treat that as "this
// user has not been provisioned yet", not as an error.
func (s *ProvisioningService) GetSubscriptionURLs(ctx context.Context, userID uuid.UUID) ([]string, error) {
	accounts, err := s.accounts.GetByUserID(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("provisioning: list accounts for sub urls: %w", err)
	}
	urls := make([]string, 0, len(accounts))
	for _, acct := range accounts {
		if acct.IsActive {
			urls = append(urls, acct.SubscriptionURL)
		}
	}
	return urls, nil
}

// nodeURL resolves a node ID to its Marzban URL via a single GetByID.
// Pulled out so deprovision/extend share a single point of resolution.
func (s *ProvisioningService) nodeURL(ctx context.Context, nodeID uuid.UUID) (string, error) {
	node, err := s.nodes.GetByID(ctx, nodeID)
	if err != nil {
		return "", err
	}
	return node.MarzbanURL, nil
}

// marzbanUsername derives a panel username from the internal user UUID.
// 12 hex chars of the UUID with dashes stripped gives ~48 bits of entropy,
// which is plenty within a single panel's namespace.
func marzbanUsername(userID uuid.UUID) string {
	hex := strings.ReplaceAll(userID.String(), "-", "")
	if len(hex) > 12 {
		hex = hex[:12]
	}
	return "vpn_" + hex
}
