package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestErrors_HideDownstreamDetails(t *testing.T) {
	secrets := []string{"secret-cart-host", "secret-card-detail", "127.0.0.1", "connection refused", "got 500"}
	check := func(t *testing.T, err error, want codes.Code) {
		t.Helper()
		if status.Code(err) != want {
			t.Fatalf("code = %v, want %v", status.Code(err), want)
		}
		msg := status.Convert(err).Message()
		if msg == "" {
			t.Error("message is empty")
		}
		for _, s := range secrets {
			if strings.Contains(msg, s) {
				t.Errorf("message %q leaks %q", msg, s)
			}
		}
	}
	t.Run("cart", func(t *testing.T) {
		e := newPinEnv(t)
		e.cart.getErr = errors.New("secret-cart-host:7070 unreachable")
		_, err := e.cs.PlaceOrder(context.Background(), pinRequest())
		check(t, err, codes.Internal)
	})
	t.Run("payment", func(t *testing.T) {
		e := newPinEnv(t)
		e.payment.err = errors.New("secret-card-detail declined by 127.0.0.1")
		_, err := e.cs.PlaceOrder(context.Background(), pinRequest())
		check(t, err, codes.Internal)
	})
	t.Run("shipping status", func(t *testing.T) {
		e := newPinEnv(t)
		e.shipCode = http.StatusInternalServerError
		_, err := e.cs.PlaceOrder(context.Background(), pinRequest())
		check(t, err, codes.Unavailable)
	})
	t.Run("shipping unreachable", func(t *testing.T) {
		e := newPinEnv(t)
		e.cs.shippingSvcAddr = "http://127.0.0.1:1"
		_, err := e.cs.PlaceOrder(context.Background(), pinRequest())
		// the quote step fails first, which today is reported as Internal
		check(t, err, codes.Internal)
	})
}
