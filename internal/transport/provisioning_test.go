// Package transport: ProvisioningService unit tests. The TransportClient
// mock panics on un-stubbed methods (see mocks/transport_client.go) so any
// surprise side-effect in the SUT shows up as a clear panic, not a quiet
// no-op.
package transport

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/domain"
	"github.com/antongavrilov88/vpn-service/internal/domain/mocks"
)

// TestProvisionUser_AllNodesHealthy: two healthy nodes → two accounts,
// no error.
func TestProvisionUser_AllNodesHealthy(t *testing.T) {
	nodes := &mocks.VPNNodeRepository{}
	accounts := &mocks.VPNAccountRepository{}
	tc := &mocks.TransportClientMock{}

	n1 := &domain.VPNNode{ID: uuid.New(), Name: "n1", MarzbanURL: "http://n1", IsActive: true, HealthStatus: domain.HealthStatusHealthy}
	n2 := &domain.VPNNode{ID: uuid.New(), Name: "n2", MarzbanURL: "http://n2", IsActive: true, HealthStatus: domain.HealthStatusHealthy}

	nodes.ListActiveFn = func(context.Context) ([]*domain.VPNNode, error) {
		return []*domain.VPNNode{n1, n2}, nil
	}
	tc.CreateUserFn = func(_ context.Context, nodeURL string, _ domain.CreateUserRequest) (string, error) {
		return "sub://" + nodeURL, nil
	}
	var createdAccounts []*domain.VPNAccount
	accounts.CreateFn = func(_ context.Context, a *domain.VPNAccount) error {
		a.ID = uuid.New()
		createdAccounts = append(createdAccounts, a)
		return nil
	}

	svc := NewProvisioningService(nodes, accounts, tc, zerolog.Nop())
	got, err := svc.ProvisionUser(context.Background(), uuid.New(), time.Time{})
	if err != nil {
		t.Fatalf("ProvisionUser: %v", err)
	}
	if len(got) != 2 {
		t.Errorf("accounts returned: got %d, want 2", len(got))
	}
	if len(createdAccounts) != 2 {
		t.Errorf("accounts persisted: got %d, want 2", len(createdAccounts))
	}
}

// TestProvisionUser_OneNodeFails_PartialSuccess: two nodes, the first
// transport call fails. The second succeeds; ProvisionUser returns one
// account and nil error.
func TestProvisionUser_OneNodeFails_PartialSuccess(t *testing.T) {
	nodes := &mocks.VPNNodeRepository{}
	accounts := &mocks.VPNAccountRepository{}
	tc := &mocks.TransportClientMock{}

	bad := &domain.VPNNode{ID: uuid.New(), Name: "bad", MarzbanURL: "http://bad", HealthStatus: domain.HealthStatusHealthy}
	good := &domain.VPNNode{ID: uuid.New(), Name: "good", MarzbanURL: "http://good", HealthStatus: domain.HealthStatusHealthy}

	nodes.ListActiveFn = func(context.Context) ([]*domain.VPNNode, error) {
		return []*domain.VPNNode{bad, good}, nil
	}
	tc.CreateUserFn = func(_ context.Context, nodeURL string, _ domain.CreateUserRequest) (string, error) {
		if nodeURL == "http://bad" {
			return "", fmt.Errorf("panel exploded")
		}
		return "sub://" + nodeURL, nil
	}
	accounts.CreateFn = func(_ context.Context, a *domain.VPNAccount) error {
		a.ID = uuid.New()
		return nil
	}

	svc := NewProvisioningService(nodes, accounts, tc, zerolog.Nop())
	got, err := svc.ProvisionUser(context.Background(), uuid.New(), time.Time{})
	if err != nil {
		t.Fatalf("ProvisionUser should not error on partial success: %v", err)
	}
	if len(got) != 1 {
		t.Errorf("accounts returned: got %d, want 1", len(got))
	}
}

// TestProvisionUser_NoActiveNodes: empty healthy set → ErrNoActiveNode.
// Note that the spec filters by HealthStatusHealthy, so an active-but-
// unhealthy node should NOT count.
func TestProvisionUser_NoActiveNodes(t *testing.T) {
	nodes := &mocks.VPNNodeRepository{}
	accounts := &mocks.VPNAccountRepository{}
	tc := &mocks.TransportClientMock{}

	// Single active-but-degraded node — must still produce ErrNoActiveNode.
	nodes.ListActiveFn = func(context.Context) ([]*domain.VPNNode, error) {
		return []*domain.VPNNode{{ID: uuid.New(), IsActive: true, HealthStatus: domain.HealthStatusDegraded}}, nil
	}

	svc := NewProvisioningService(nodes, accounts, tc, zerolog.Nop())
	_, err := svc.ProvisionUser(context.Background(), uuid.New(), time.Time{})
	if !errors.Is(err, domain.ErrNoActiveNode) {
		t.Errorf("want ErrNoActiveNode, got %v", err)
	}
}
