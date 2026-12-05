package peer

import (
	"context"
	"errors"
	"sync"

	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// PeerAlertStore keeps peer alerts in the common durable alert table.
type PeerAlertStore interface {
	PendingAnswerStore
	DueAlerts(context.Context) ([]types.AlertRecord, error)
	MarkAlertSent(context.Context, string) error
}

// PeerAlerts publishes peer alerts using the caller's configured alert chain.
// Both the relay and the monitor can share it. Repeated calls recover failed
// notifications and honor the store's repeat interval.
type PeerAlerts struct {
	PeerAlertStore
	notify func(context.Context, types.AlertRecord) error
	mu     sync.Mutex
}

func NewPeerAlerts(db PeerAlertStore, notify func(context.Context, types.AlertRecord) error) *PeerAlerts {
	return &PeerAlerts{PeerAlertStore: db, notify: notify}
}

func (a *PeerAlerts) OpenAlert(ctx context.Context, alert types.AlertRecord) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.PeerAlertStore.OpenAlert(ctx, alert); err != nil {
		return err
	}
	if a.notify == nil {
		return nil
	}
	due, err := a.DueAlerts(ctx)
	if err != nil {
		return err
	}
	for _, pending := range due {
		if pending.ID != alert.ID {
			continue
		}
		if err := a.notify(ctx, pending); err != nil {
			return err
		}
		if err := a.MarkAlertSent(ctx, pending.ID); !errors.Is(err, store.ErrNotFound) {
			return err
		}
	}
	return nil
}
