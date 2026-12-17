package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

// writeThrowawayCert makes a self-signed certificate for 127.0.0.1 at run
// time. It returns the certificate file and the key file. The certificate
// also works as the CA file.
func writeThrowawayCert(t *testing.T) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "checkout-test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile = filepath.Join(dir, "cert.pem")
	keyFile = filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

// startHealthServer serves the gRPC health service with the given option.
func startHealthServer(t *testing.T, opt grpc.ServerOption) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(opt)
	healthpb.RegisterHealthServer(srv, health.NewServer())
	go srv.Serve(l)
	t.Cleanup(srv.Stop)
	return l.Addr().String()
}

func checkHealth(addr string, opt grpc.DialOption) error {
	conn, err := grpc.NewClient(addr, opt)
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err = healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
	return err
}

func clearTLSEnv(t *testing.T) {
	t.Setenv("CHECKOUT_TLS_CERT_FILE", "")
	t.Setenv("CHECKOUT_TLS_KEY_FILE", "")
	t.Setenv("CHECKOUT_TLS_CA_FILE", "")
}

func TestTLSOff_PlaintextWorks(t *testing.T) {
	clearTLSEnv(t)
	opt, err := tlsServerOption()
	if err != nil {
		t.Fatal(err)
	}
	addr := startHealthServer(t, opt)
	if err := checkHealth(addr, grpc.WithTransportCredentials(insecure.NewCredentials())); err != nil {
		t.Fatalf("plaintext health check: %v", err)
	}
	// the outbound clients also stay plaintext
	if err := checkHealth(addr, grpc.WithTransportCredentials(clientTransportCreds())); err != nil {
		t.Fatalf("client from mustCreateClient creds: %v", err)
	}
}

func TestTLSOn_RefusesPlaintextAndServesTLS(t *testing.T) {
	certFile, keyFile := writeThrowawayCert(t)
	clearTLSEnv(t)
	t.Setenv("CHECKOUT_TLS_CERT_FILE", certFile)
	t.Setenv("CHECKOUT_TLS_KEY_FILE", keyFile)
	t.Setenv("CHECKOUT_TLS_CA_FILE", certFile)

	opt, err := tlsServerOption()
	if err != nil {
		t.Fatal(err)
	}
	addr := startHealthServer(t, opt)

	if err := checkHealth(addr, grpc.WithTransportCredentials(insecure.NewCredentials())); err == nil {
		t.Error("plaintext call succeeded against a TLS server")
	}
	if err := checkHealth(addr, grpc.WithTransportCredentials(clientTransportCreds())); err != nil {
		t.Errorf("TLS call with the CA failed: %v", err)
	}

	// a client that trusts a different CA must refuse the server
	otherCA, _ := writeThrowawayCert(t)
	t.Setenv("CHECKOUT_TLS_CA_FILE", otherCA)
	if err := checkHealth(addr, grpc.WithTransportCredentials(clientTransportCreds())); err == nil {
		t.Error("client accepted a server certificate from an unknown CA")
	}

	// mustCreateClient itself picks up the CA
	t.Setenv("CHECKOUT_TLS_CA_FILE", certFile)
	logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	conn := mustCreateClient(addr)
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{}); err != nil {
		t.Errorf("mustCreateClient over TLS: %v", err)
	}
}

func TestTLSOn_CertWithoutKeyStopsAtStart(t *testing.T) {
	certFile, keyFile := writeThrowawayCert(t)
	clearTLSEnv(t)
	t.Setenv("CHECKOUT_TLS_CERT_FILE", certFile)
	if _, err := tlsServerOption(); err == nil {
		t.Error("cert without key must be an error")
	}
	t.Setenv("CHECKOUT_TLS_CERT_FILE", "")
	t.Setenv("CHECKOUT_TLS_KEY_FILE", keyFile)
	if _, err := tlsServerOption(); err == nil {
		t.Error("key without cert must be an error")
	}
}
