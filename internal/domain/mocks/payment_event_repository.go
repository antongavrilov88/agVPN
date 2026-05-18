// Package mocks: PaymentEventRepository test double.
//
// Repo-mock style (zero values when Fn is nil) deliberately matches the other
// repository mocks rather than the panic-on-unset TransportClientMock: webhook
// handler tests routinely don't care about IsProcessed, so a nil-returning
// default keeps the test setup minimal.
package mocks

import (
	"context"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// PaymentEventRepository is a hand-written mock of domain.PaymentEventRepository.
type PaymentEventRepository struct {
	RecordFn      func(ctx context.Context, event *domain.PaymentEvent) error
	IsProcessedFn func(ctx context.Context, provider, eventID string) (bool, error)
}

var _ domain.PaymentEventRepository = (*PaymentEventRepository)(nil)

// Record invokes RecordFn or returns nil if unset.
func (m *PaymentEventRepository) Record(ctx context.Context, event *domain.PaymentEvent) error {
	if m.RecordFn == nil {
		return nil
	}
	return m.RecordFn(ctx, event)
}

// IsProcessed invokes IsProcessedFn or returns (false, nil) if unset.
func (m *PaymentEventRepository) IsProcessed(ctx context.Context, provider, eventID string) (bool, error) {
	if m.IsProcessedFn == nil {
		return false, nil
	}
	return m.IsProcessedFn(ctx, provider, eventID)
}
