package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const testAuthKey = "test-signing-key"

func testToken(key, userID string) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(userID))
	return hex.EncodeToString(m.Sum(nil))
}

func withAuthHeader(value string) context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", value))
}

func TestAuthOff_NoTokenAccepted(t *testing.T) {
	e := newPinEnv(t) // zero value: switch off
	if _, err := e.cs.PlaceOrder(context.Background(), pinRequest()); err != nil {
		t.Fatalf("PlaceOrder without token: %v", err)
	}
	if len(e.payment.charged) != 1 {
		t.Errorf("charges = %d, want 1", len(e.payment.charged))
	}
}

func TestAuthOn_RejectsMissingOrWrongToken(t *testing.T) {
	good := testToken(testAuthKey, "user-1")
	cases := map[string]context.Context{
		"no metadata":      context.Background(),
		"empty header":     withAuthHeader(""),
		"no bearer prefix": withAuthHeader(good),
		"wrong token":      withAuthHeader("Bearer " + testToken("other-key", "user-1")),
		"other user":       withAuthHeader("Bearer " + testToken(testAuthKey, "user-2")),
		"upper case":       withAuthHeader("Bearer " + "A" + good[1:]),
		"garbage":          withAuthHeader("Bearer not-hex"),
	}
	for name, ctx := range cases {
		t.Run(name, func(t *testing.T) {
			e := newPinEnv(t)
			e.cs.auth = authFromKey(testAuthKey)
			_, err := e.cs.PlaceOrder(ctx, pinRequest())
			if status.Code(err) != codes.Unauthenticated {
				t.Fatalf("code = %v, want Unauthenticated", status.Code(err))
			}
			if len(e.payment.charged) != 0 || e.shipped != 0 || e.emailed != 0 || len(e.cart.emptied) != 0 {
				t.Error("a downstream service was called")
			}
		})
	}
}

func TestAuthOn_AcceptsValidToken(t *testing.T) {
	e := newPinEnv(t)
	e.cs.auth = authFromKey(testAuthKey)
	ctx := withAuthHeader("Bearer " + testToken(testAuthKey, "user-1"))
	resp, err := e.cs.PlaceOrder(ctx, pinRequest())
	if err != nil {
		t.Fatalf("PlaceOrder: %v", err)
	}
	if resp.GetOrder().GetOrderId() == "" || len(e.payment.charged) != 1 {
		t.Errorf("order not placed: %v", resp)
	}
}

func TestAuthFromEnv(t *testing.T) {
	t.Setenv("CHECKOUT_AUTH_KEY", "")
	if authFromEnv() != nil {
		t.Error("unset key must mean off")
	}
	t.Setenv("CHECKOUT_AUTH_KEY", testAuthKey)
	if authFromEnv() == nil {
		t.Error("set key must turn the switch on")
	}
}
