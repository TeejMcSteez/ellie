package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ellie/internal/config"
	"ellie/internal/gateway"
	"ellie/internal/protocol"
	"ellie/internal/provider"
	"ellie/internal/provider/fake"
)

// gatewayConfig is a gateway with one agent on the fake provider "p".
func gatewayConfig(t *testing.T, id, listen, dataDir string) config.Config {
	t.Helper()
	return config.Config{
		ID:          id,
		Listen:      listen,
		DataDir:     dataDir,
		Coordinator: "coordinator",
		Agents:      map[string]config.Agent{"coordinator": {Provider: "p", Model: "m"}},
	}
}

// hello makes each gateway answer once with its own name.
func hello(c config.Config) map[string]provider.Provider {
	return map[string]provider.Provider{"p": fake.New(fake.Text("Hello from " + c.ID + "."))}
}

// serving starts cfg's app and runs it until stop is called or the test
// ends.
func serving(t *testing.T, cfg config.Config) (a *app, stop func()) {
	t.Helper()
	a, err := newApp(t.Context(), cfg, hello, false, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.run(ctx) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
	}
	t.Cleanup(stop)
	return a, stop
}

// until runs cmd until it gives an error with code want (empty for none),
// failing the test if it gives anything else or takes too long.
func until(t *testing.T, e env, want protocol.Code, cmd ...string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		err := e.run(t.Context(), cmd)
		switch got := protocol.CodeOf(err); {
		case err == nil && want == "", err != nil && got == want:
			return
		case got != protocol.CodeUnavailable && err != nil:
			t.Fatalf("%s: %v", strings.Join(cmd, " "), err)
		case time.Now().After(deadline):
			t.Fatalf("%s: still %v, want %q", strings.Join(cmd, " "), err, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestRemoteChild is stage 9's proof: a parent mounts a child that serves
// HTTPS with its own certificate, reaches it through the parent, sees it go
// down when it stops and reconnects when it comes back.
func TestRemoteChild(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath := selfSigned(t, dir)
	labCfg := gatewayConfig(t, "lab", "127.0.0.1:0", filepath.Join(dir, "lab"))
	labCfg.TLS = &config.TLS{Cert: certPath, Key: keyPath}
	lab, stopLab := serving(t, labCfg)
	if !strings.HasPrefix(lab.url(), "https://") {
		t.Fatalf("lab serves at %s, want https", lab.url())
	}

	e, out := testEnv(t)
	if err := e.run(t.Context(), []string{"login", "-url", lab.url(), "-print", lab.setupToken}); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("login without -ca: %v, want the certificate refused", err)
	}
	if err := e.run(t.Context(), []string{"login", "-url", lab.url(), "-ca", certPath, "-print", lab.setupToken}); err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSpace(out.String())

	rootCfg := gatewayConfig(t, "root", "127.0.0.1:0", filepath.Join(dir, "root"))
	rootCfg.Children = []config.Child{{ID: "lab", Remote: &config.Remote{URL: lab.url(), Token: token, CA: certPath}}}
	root, _ := serving(t, rootCfg)
	if err := e.run(t.Context(), []string{"login", "-url", root.url(), root.setupToken}); err != nil {
		t.Fatal(err)
	}

	until(t, e, "", "tasks", "-gateway", "lab")
	out.Reset()
	if err := e.run(t.Context(), []string{"chat", "-gateway", "lab", "-timeout", "10s", "Hi"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "Hello from lab.\n" {
		t.Errorf("chat -gateway lab printed %q, want the remote child's reply", got)
	}

	stopLab()
	until(t, e, protocol.CodeUnavailable, "tasks", "-gateway", "lab")

	// Back on the same address and data, so the parent's token still works.
	labCfg.Listen = lab.ln.Addr().String()
	serving(t, labCfg)
	until(t, e, "", "tasks", "-gateway", "lab")
}

// TestRemoteLoop mounts a gateway on itself through its own address, which
// the instance IDs exchanged on connect show to be a loop.
func TestRemoteLoop(t *testing.T) {
	cfg := gatewayConfig(t, "root", "127.0.0.1:0", t.TempDir())
	first, stop := serving(t, cfg)
	e, out := testEnv(t)
	if err := e.run(t.Context(), []string{"login", "-url", first.url(), "-print", first.setupToken}); err != nil {
		t.Fatal(err)
	}
	stop()

	token := strings.TrimSpace(out.String())
	cfg.Listen = first.ln.Addr().String()
	cfg.Children = []config.Child{{ID: "self", Remote: &config.Remote{URL: first.url(), Token: token}}}
	a, _ := serving(t, cfg)
	c := client{creds: credentials{URL: a.url(), Token: token}, http: e.http}
	deadline := time.Now().Add(10 * time.Second)
	for {
		var info gateway.InfoResult
		if err := c.call(t.Context(), gateway.MethodInfo, gateway.Empty{}, &info); err != nil {
			t.Fatal(err)
		}
		if s := info.Children[0]; strings.Contains(s.Error, "loop") {
			break
		} else if s.Up || time.Now().After(deadline) {
			t.Fatalf("self = %+v, want it refused as a loop", s)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// selfSigned writes a certificate for 127.0.0.1 that signs itself, and its
// key, into dir.
func selfSigned(t *testing.T, dir string) (certPath, keyPath string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "lab"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPath, keyPath = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	for path, block := range map[string]*pem.Block{
		certPath: {Type: "CERTIFICATE", Bytes: der},
		keyPath:  {Type: "PRIVATE KEY", Bytes: keyDER},
	} {
		if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return certPath, keyPath
}
