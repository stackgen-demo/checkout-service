package main

import (
	"context"
	"math"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/open-telemetry/opentelemetry-demo/src/checkout/genproto/oteldemo"
)

type placeResult struct {
	resp *pb.PlaceOrderResponse
	err  error
}

// placeWithin runs PlaceOrder and fails the test when it takes longer than d.
func placeWithin(t *testing.T, d time.Duration, cs *checkout, req *pb.PlaceOrderRequest) placeResult {
	t.Helper()
	done := make(chan placeResult, 1)
	go func() {
		resp, err := cs.PlaceOrder(context.Background(), req)
		done <- placeResult{resp, err}
	}()
	select {
	case r := <-done:
		return r
	case <-time.After(d):
		t.Fatalf("PlaceOrder still running after %v", d)
		return placeResult{}
	}
}

func TestQuantity_RejectsBelowOne(t *testing.T) {
	for _, q := range []int32{0, -1, math.MinInt32} {
		e := newPinEnv(t)
		e.cart.items = []*pb.CartItem{{ProductId: "P1", Quantity: q}}
		r := placeWithin(t, 5*time.Second, e.cs, pinRequest())
		if status.Code(r.err) != codes.InvalidArgument {
			t.Errorf("quantity %d: code = %v, want InvalidArgument", q, status.Code(r.err))
		}
		if len(e.payment.charged) != 0 || e.shipped != 0 || e.emailed != 0 {
			t.Errorf("quantity %d: must not charge, ship or email", q)
		}
		if len(e.cart.emptied) != 0 {
			t.Errorf("quantity %d: must not empty the cart", q)
		}
	}
}

func TestQuantity_HugeQuantityIsFast(t *testing.T) {
	e := newPinEnv(t)
	e.cart.items = []*pb.CartItem{{ProductId: "P1", Quantity: math.MaxInt32}}
	r := placeWithin(t, 3*time.Second, e.cs, pinRequest())
	if r.err != nil {
		t.Fatalf("PlaceOrder: %v", r.err)
	}
	// shipping 5 + price 10 * 2147483647
	if got := e.payment.charged[0].GetUnits(); got != 5+10*int64(math.MaxInt32) {
		t.Errorf("charged units = %d", got)
	}
}

func TestQuantity_OverflowIsRefused(t *testing.T) {
	e := newPinEnv(t)
	e.cs.productCatalogSvcClient = &fakeCatalog{price: &pb.Money{CurrencyCode: "USD", Units: math.MaxInt64 / 2}}
	r := placeWithin(t, 3*time.Second, e.cs, pinRequest())
	if status.Code(r.err) != codes.InvalidArgument {
		t.Errorf("code = %v, want InvalidArgument", status.Code(r.err))
	}
	if len(e.payment.charged) != 0 {
		t.Error("must not charge")
	}
}
