package router

import (
	"context"
	"testing"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// Local drivers such as inbox use Notification to keep alerts out of the
// open escalation count, so the local path must pass it through.
func TestLocalDeliveryPropagatesNotificationFlag(t *testing.T) {
	d := &fakeDriver{open: make(map[string]bool)}
	r, _, _ := makeRouter(map[string]config.ChannelConfig{"first": {Home: "*"}}, map[string]types.Driver{"first": d}, nil, nil)
	req := types.DeliverRequest{DeliveryID: "alert-1", EscalationID: "esc-1",
		Envelope: types.Envelope{IdempotencyKey: "k", Project: "default", Question: "q"}}
	if _, err := r.Notify(context.Background(), "first", req, "Alert: breaker"); err != nil {
		t.Fatal(err)
	}
	req.DeliveryID = "esc-1:delivery:0"
	if _, err := r.Deliver(context.Background(), "first", req, ""); err != nil {
		t.Fatal(err)
	}
	if len(d.requests) != 2 || !d.requests[0].Notification || d.requests[1].Notification {
		t.Fatalf("notification flags = %+v", d.requests)
	}
}
