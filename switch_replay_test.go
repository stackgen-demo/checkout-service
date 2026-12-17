package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pb "github.com/open-telemetry/opentelemetry-demo/src/checkout/genproto/oteldemo"
)

func withIdempotencyKey(key string) context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs("idempotency-key", key))
}

func TestReplayOff_RepeatChargesAgain(t *testing.T) {
	e := newPinEnv(t) // zero value: switch off
	ctx := withIdempotencyKey("k1")
	first, err := e.cs.PlaceOrder(ctx, pinRequest())
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.cs.PlaceOrder(ctx, pinRequest())
	if err != nil {
		t.Fatal(err)
	}
	if first.GetOrder().GetOrderId() == second.GetOrder().GetOrderId() {
		t.Error("two orders share an id")
	}
	if len(e.payment.charged) != 2 || e.shipped != 2 || e.emailed != 2 {
		t.Errorf("charges=%d shipments=%d emails=%d, want 2 each", len(e.payment.charged), e.shipped, e.emailed)
	}
}

func TestReplayOn_RepeatReturnsFirstOrder(t *testing.T) {
	e := newPinEnv(t)
	e.cs.replay = newReplayGuard(10 * time.Minute)
	ctx := withIdempotencyKey("k1")
	first, err := e.cs.PlaceOrder(ctx, pinRequest())
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.cs.PlaceOrder(ctx, pinRequest())
	if err != nil {
		t.Fatal(err)
	}
	if first.GetOrder().GetOrderId() == "" || first.GetOrder().GetOrderId() != second.GetOrder().GetOrderId() {
		t.Errorf("order ids %q and %q, want the same", first.GetOrder().GetOrderId(), second.GetOrder().GetOrderId())
	}
	if len(e.payment.charged) != 1 || e.shipped != 1 || e.emailed != 1 || len(e.cart.emptied) != 1 {
		t.Errorf("charges=%d shipments=%d emails=%d, want 1 each", len(e.payment.charged), e.shipped, e.emailed)
	}

	// another key, or no key, is a new order
	if _, err := e.cs.PlaceOrder(withIdempotencyKey("k2"), pinRequest()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.cs.PlaceOrder(context.Background(), pinRequest()); err != nil {
		t.Fatal(err)
	}
	if len(e.payment.charged) != 3 {
		t.Errorf("charges = %d, want 3", len(e.payment.charged))
	}
	// the same key for another user is a new order
	other := pinRequest()
	other.UserId = "user-2"
	if _, err := e.cs.PlaceOrder(ctx, other); err != nil {
		t.Fatal(err)
	}
	if len(e.payment.charged) != 4 {
		t.Errorf("charges = %d, want 4", len(e.payment.charged))
	}
}

func TestReplayOn_AnswerExpiresAfterTTL(t *testing.T) {
	e := newPinEnv(t)
	g := newReplayGuard(10 * time.Minute)
	now := time.Now()
	g.now = func() time.Time { return now }
	e.cs.replay = g
	ctx := withIdempotencyKey("k1")
	if _, err := e.cs.PlaceOrder(ctx, pinRequest()); err != nil {
		t.Fatal(err)
	}
	now = now.Add(11 * time.Minute)
	if _, err := e.cs.PlaceOrder(ctx, pinRequest()); err != nil {
		t.Fatal(err)
	}
	if len(e.payment.charged) != 2 {
		t.Errorf("charges = %d, want 2 after the TTL", len(e.payment.charged))
	}
}

func TestReplayOn_FailedOrderIsNotRemembered(t *testing.T) {
	e := newPinEnv(t)
	e.cs.replay = newReplayGuard(time.Minute)
	ctx := withIdempotencyKey("k1")
	e.payment.err = status.Error(codes.Unavailable, "down")
	if _, err := e.cs.PlaceOrder(ctx, pinRequest()); err == nil {
		t.Fatal("want an error")
	}
	e.payment.err = nil
	if _, err := e.cs.PlaceOrder(ctx, pinRequest()); err != nil {
		t.Fatalf("retry after failure: %v", err)
	}
	if len(e.payment.charged) != 1 {
		t.Errorf("charges = %d, want 1", len(e.payment.charged))
	}
}

// blockingPayment holds Charge until release is closed.
type blockingPayment struct {
	*fakePayment
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingPayment) Charge(ctx context.Context, in *pb.ChargeRequest, opts ...grpc.CallOption) (*pb.ChargeResponse, error) {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return b.fakePayment.Charge(ctx, in, opts...)
}

func TestReplayOn_OnlyOneOrderPerUserAtATime(t *testing.T) {
	e := newPinEnv(t)
	e.cs.replay = newReplayGuard(time.Minute)
	bp := &blockingPayment{fakePayment: e.payment, entered: make(chan struct{}), release: make(chan struct{})}
	e.cs.paymentSvcClient = bp

	firstDone := make(chan error, 1)
	go func() {
		_, err := e.cs.PlaceOrder(context.Background(), pinRequest())
		firstDone <- err
	}()
	<-bp.entered

	if _, err := e.cs.PlaceOrder(context.Background(), pinRequest()); status.Code(err) != codes.Aborted {
		t.Errorf("second order for the same user: code = %v, want Aborted", status.Code(err))
	}
	close(bp.release)
	if err := <-firstDone; err != nil {
		t.Fatalf("first order: %v", err)
	}
	// the user is free again
	if _, err := e.cs.PlaceOrder(context.Background(), pinRequest()); err != nil {
		t.Errorf("order after the first finished: %v", err)
	}
}

func TestReplayOn_FailedEmptyCartDoesNotFailOrder(t *testing.T) {
	e := newPinEnv(t)
	e.cs.replay = newReplayGuard(time.Minute)
	e.cart.emptyErr = status.Error(codes.Unavailable, "cart down")
	if _, err := e.cs.PlaceOrder(context.Background(), pinRequest()); err != nil {
		t.Fatalf("PlaceOrder: %v", err)
	}
}

func TestReplayFromEnv(t *testing.T) {
	t.Setenv("CHECKOUT_IDEMPOTENCY_TTL", "")
	if g, err := replayFromEnv(); g != nil || err != nil {
		t.Errorf("unset: got %v, %v; want off", g, err)
	}
	t.Setenv("CHECKOUT_IDEMPOTENCY_TTL", "10m")
	if g, err := replayFromEnv(); g == nil || err != nil {
		t.Errorf("10m: got %v, %v; want on", g, err)
	}
	for _, bad := range []string{"abc", "10", "0s", "-5m"} {
		t.Setenv("CHECKOUT_IDEMPOTENCY_TTL", bad)
		if _, err := replayFromEnv(); err == nil {
			t.Errorf("%q must be an error", bad)
		}
	}
}
