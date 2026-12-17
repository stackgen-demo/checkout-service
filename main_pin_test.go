package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace/noop"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	pb "github.com/open-telemetry/opentelemetry-demo/src/checkout/genproto/oteldemo"
)

// These tests pin today's behaviour of the checkout service. They are never
// edited after the first commit. They build &checkout{...} directly, so the
// zero-value struct must keep working.

type fakeCart struct {
	pb.CartServiceClient
	mu       sync.Mutex
	items    []*pb.CartItem
	getErr   error
	emptied  []string
	emptyErr error
}

func (f *fakeCart) GetCart(ctx context.Context, in *pb.GetCartRequest, _ ...grpc.CallOption) (*pb.Cart, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	return &pb.Cart{UserId: in.UserId, Items: f.items}, nil
}

func (f *fakeCart) EmptyCart(ctx context.Context, in *pb.EmptyCartRequest, _ ...grpc.CallOption) (*pb.Empty, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.emptied = append(f.emptied, in.UserId)
	return &pb.Empty{}, f.emptyErr
}

type fakeCatalog struct {
	pb.ProductCatalogServiceClient
	price *pb.Money
}

func (f *fakeCatalog) GetProduct(ctx context.Context, in *pb.GetProductRequest, _ ...grpc.CallOption) (*pb.Product, error) {
	return &pb.Product{Id: in.Id, PriceUsd: f.price}, nil
}

type fakeCurrency struct {
	pb.CurrencyServiceClient
}

// Convert keeps the amount and relabels the currency code.
func (f *fakeCurrency) Convert(ctx context.Context, in *pb.CurrencyConversionRequest, _ ...grpc.CallOption) (*pb.Money, error) {
	return &pb.Money{CurrencyCode: in.ToCode, Units: in.From.Units, Nanos: in.From.Nanos}, nil
}

type fakePayment struct {
	pb.PaymentServiceClient
	mu      sync.Mutex
	err     error
	charged []*pb.Money
}

func (f *fakePayment) Charge(ctx context.Context, in *pb.ChargeRequest, _ ...grpc.CallOption) (*pb.ChargeResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	f.charged = append(f.charged, in.Amount)
	return &pb.ChargeResponse{TransactionId: "tx-123"}, nil
}

type pinEnv struct {
	cs       *checkout
	cart     *fakeCart
	payment  *fakePayment
	mu       sync.Mutex
	shipped  int
	emailed  int
	shipCode int
}

func newPinEnv(t *testing.T) *pinEnv {
	t.Helper()
	tracer = noop.NewTracerProvider().Tracer("pin")
	logger = slog.New(slog.NewTextHandler(io.Discard, nil))

	e := &pinEnv{shipCode: http.StatusOK}
	e.cart = &fakeCart{items: []*pb.CartItem{{ProductId: "P1", Quantity: 2}}}
	e.payment = &fakePayment{}

	shipping := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		code := e.shipCode
		e.mu.Unlock()
		switch r.URL.Path {
		case "/get-quote":
			json.NewEncoder(w).Encode(map[string]any{"cost_usd": map[string]any{"currency_code": "USD", "units": 5, "nanos": 0}})
		case "/ship-order":
			if code != http.StatusOK {
				w.WriteHeader(code)
				return
			}
			e.mu.Lock()
			e.shipped++
			e.mu.Unlock()
			json.NewEncoder(w).Encode(map[string]any{"tracking_id": "TRACK-1"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(shipping.Close)
	email := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/send_order_confirmation" {
			e.mu.Lock()
			e.emailed++
			e.mu.Unlock()
		}
	}))
	t.Cleanup(email.Close)

	e.cs = &checkout{
		shippingSvcAddr:         shipping.URL,
		emailSvcAddr:            email.URL,
		cartSvcClient:           e.cart,
		productCatalogSvcClient: &fakeCatalog{price: &pb.Money{CurrencyCode: "USD", Units: 10}},
		currencySvcClient:       &fakeCurrency{},
		paymentSvcClient:        e.payment,
	}
	return e
}

func pinRequest() *pb.PlaceOrderRequest {
	return &pb.PlaceOrderRequest{
		UserId:       "user-1",
		UserCurrency: "USD",
		Email:        "a@example.com",
		Address:      &pb.Address{StreetAddress: "1 Main St", City: "X", State: "CA", Country: "US", ZipCode: "94000"},
		CreditCard:   &pb.CreditCardInfo{CreditCardNumber: "4111111111111111"},
	}
}

func TestPin_PlaceOrderHappyPath(t *testing.T) {
	e := newPinEnv(t)
	resp, err := e.cs.PlaceOrder(context.Background(), pinRequest())
	if err != nil {
		t.Fatalf("PlaceOrder: %v", err)
	}
	o := resp.GetOrder()
	if o.GetOrderId() == "" {
		t.Error("empty order id")
	}
	if o.GetShippingTrackingId() != "TRACK-1" {
		t.Errorf("tracking id = %q", o.GetShippingTrackingId())
	}
	if o.GetShippingCost().GetUnits() != 5 || o.GetShippingCost().GetCurrencyCode() != "USD" {
		t.Errorf("shipping cost = %v", o.GetShippingCost())
	}
	if len(o.GetItems()) != 1 || o.GetItems()[0].GetItem().GetQuantity() != 2 {
		t.Errorf("items = %v", o.GetItems())
	}
	// total = shipping 5 + price 10 * quantity 2 = 25
	if len(e.payment.charged) != 1 {
		t.Fatalf("charges = %d, want 1", len(e.payment.charged))
	}
	if got := e.payment.charged[0]; got.GetUnits() != 25 || got.GetNanos() != 0 || got.GetCurrencyCode() != "USD" {
		t.Errorf("charged %v, want 25 USD", got)
	}
	if len(e.cart.emptied) != 1 || e.cart.emptied[0] != "user-1" {
		t.Errorf("cart emptied = %v", e.cart.emptied)
	}
	if e.shipped != 1 {
		t.Errorf("shipments = %d", e.shipped)
	}
	if e.emailed != 1 {
		t.Errorf("emails = %d", e.emailed)
	}
}

func TestPin_PlaceOrderErrorCodes(t *testing.T) {
	t.Run("cart failure is Internal", func(t *testing.T) {
		e := newPinEnv(t)
		e.cart.getErr = status.Error(codes.Unavailable, "cart down")
		_, err := e.cs.PlaceOrder(context.Background(), pinRequest())
		if status.Code(err) != codes.Internal {
			t.Errorf("code = %v, want Internal", status.Code(err))
		}
		if len(e.payment.charged) != 0 || e.shipped != 0 {
			t.Error("must not charge or ship")
		}
	})
	t.Run("payment failure is Internal and nothing ships", func(t *testing.T) {
		e := newPinEnv(t)
		e.payment.err = status.Error(codes.Unavailable, "payment down")
		_, err := e.cs.PlaceOrder(context.Background(), pinRequest())
		if status.Code(err) != codes.Internal {
			t.Errorf("code = %v, want Internal", status.Code(err))
		}
		if e.shipped != 0 {
			t.Error("must not ship after a failed charge")
		}
	})
	t.Run("shipping failure is Unavailable", func(t *testing.T) {
		e := newPinEnv(t)
		e.shipCode = http.StatusInternalServerError
		_, err := e.cs.PlaceOrder(context.Background(), pinRequest())
		if status.Code(err) != codes.Unavailable {
			t.Errorf("code = %v, want Unavailable", status.Code(err))
		}
	})
}

func TestPin_AppStartsAndAnswersHealth(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "checkout-bin")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()

	unused := "127.0.0.1:1"
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(),
		fmt.Sprintf("CHECKOUT_PORT=%d", port),
		"SHIPPING_ADDR="+unused,
		"PRODUCT_CATALOG_ADDR="+unused,
		"CART_ADDR="+unused,
		"CURRENCY_ADDR="+unused,
		"EMAIL_ADDR="+unused,
		"PAYMENT_ADDR="+unused,
		"KAFKA_ADDR=",
		"OTEL_SDK_DISABLED=true",
	)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })

	conn, err := grpc.NewClient(fmt.Sprintf("127.0.0.1:%d", port), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	hc := healthpb.NewHealthClient(conn)

	var lastErr error
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		resp, err := hc.Check(ctx, &healthpb.HealthCheckRequest{})
		cancel()
		if err == nil {
			if resp.GetStatus() != healthpb.HealthCheckResponse_SERVING {
				t.Fatalf("status = %v, want SERVING", resp.GetStatus())
			}
			return
		}
		lastErr = err
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("health check never answered: %v", lastErr)
}
