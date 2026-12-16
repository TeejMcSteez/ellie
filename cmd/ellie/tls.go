package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"

	"ellie/internal/config"
)

// serverTLS loads the certificate a gateway serves HTTPS with.
func serverTLS(c config.TLS) (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(c.Cert, c.Key)
	if err != nil {
		return nil, fmt.Errorf("tls: %w", err)
	}
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, nil
}

// trusting returns a TLS config that trusts only the certificates in the
// PEM file at caPath, for a gateway with a certificate it made itself. An
// empty caPath returns nil, which trusts the system's authorities.
func trusting(caPath string) (*tls.Config, error) {
	if caPath == "" {
		return nil, nil
	}
	data, err := os.ReadFile(caPath)
	if err != nil {
		return nil, fmt.Errorf("ca: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("ca %s: no PEM certificates in it", caPath)
	}
	return &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, nil
}

// httpClient returns base, or a client that trusts only caPath's
// certificates when caPath is set.
func httpClient(base *http.Client, caPath string) (*http.Client, error) {
	cfg, err := trusting(caPath)
	if cfg == nil || err != nil {
		return base, err
	}
	return &http.Client{Transport: &http.Transport{TLSClientConfig: cfg, Proxy: http.ProxyFromEnvironment}}, nil
}

// reachable reports whether a listener at addr can be reached from other
// machines, which it can unless it is bound to loopback.
func reachable(addr net.Addr) bool {
	tcp, ok := addr.(*net.TCPAddr)
	if !ok {
		return true
	}
	ip, ok := netip.AddrFromSlice(tcp.IP)
	return !ok || !ip.Unmap().IsLoopback()
}

// errNoCA is returned for -ca without an https address.
var errNoCA = errors.New("-ca applies to an https address only")
