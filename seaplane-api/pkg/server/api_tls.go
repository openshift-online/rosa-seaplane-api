package server

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/config"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var apiTLSHandshakeFailures = promauto.NewCounter(prometheus.CounterOpts{
	Name: "platform_api_tls_handshake_failures_total",
	Help: "Platform API TLS connections that closed before completing the handshake.",
})

func observeAPITLSConnection(conn net.Conn, state http.ConnState) {
	if state == http.StateClosed {
		if tlsConn, ok := conn.(*tls.Conn); ok && !tlsConn.ConnectionState().HandshakeComplete {
			apiTLSHandshakeFailures.Inc()
		}
	}
}

func newAPITLSConfig(cfg config.APITLSConfig, logger *slog.Logger) (*tls.Config, error) {
	if cfg.CertFile == "" && cfg.KeyFile == "" && cfg.ServerCAFile == "" && cfg.ClientCAFile == "" && cfg.ClientCASHA256 == "" && len(cfg.ClientAllowedNames) == 0 {
		return nil, nil
	}
	if cfg.CertFile == "" || cfg.KeyFile == "" || cfg.ClientCAFile == "" || cfg.ClientCASHA256 == "" || len(cfg.ClientAllowedNames) == 0 {
		return nil, fmt.Errorf("server certificate, private key, client CA, CA SHA-256, and allowed client names must all be configured")
	}

	names := make(map[string]struct{}, len(cfg.ClientAllowedNames))
	for _, name := range cfg.ClientAllowedNames {
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" || strings.Contains(name, "*") {
			return nil, fmt.Errorf("allowed client names must be nonempty exact certificate names")
		}
		names[name] = struct{}{}
	}

	caPEM, err := os.ReadFile(cfg.ClientCAFile)
	if err != nil {
		return nil, fmt.Errorf("read client CA: %w", err)
	}
	digest := sha256.Sum256(caPEM)
	if !strings.EqualFold(hex.EncodeToString(digest[:]), cfg.ClientCASHA256) {
		return nil, fmt.Errorf("client CA does not match the configured SHA-256")
	}
	caPool := x509.NewCertPool()
	if !caPool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("client CA file contains no valid certificates")
	}

	certificate := &apiServerCertificate{files: [3]string{cfg.CertFile, cfg.KeyFile, cfg.ServerCAFile}, logger: logger}
	if err := certificate.reload(); err != nil {
		return nil, fmt.Errorf("load server certificate: %w", err)
	}
	return &tls.Config{
		MinVersion:     tls.VersionTLS12,
		ClientAuth:     tls.RequireAndVerifyClientCert,
		ClientCAs:      caPool,
		GetCertificate: certificate.get,
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.VerifiedChains) == 0 || len(state.PeerCertificates) == 0 {
				return fmt.Errorf("API Gateway client certificate was not verified")
			}
			peer := state.PeerCertificates[0]
			peerNames := peer.DNSNames
			if len(peerNames) == 0 {
				peerNames = []string{peer.Subject.CommonName}
			}
			for _, name := range peerNames {
				if _, ok := names[strings.ToLower(name)]; ok {
					logger.Debug("verified API Gateway client certificate", "subject", peer.Subject.String())
					return nil
				}
			}
			return fmt.Errorf("API Gateway client certificate name is not allowed")
		},
	}, nil
}

// apiServerCertificate watches the Secret's resolved files. Kubernetes can
// replace them independently of the visible symlinks. A handshake during a
// refresh uses the last matching certificate and key until the new pair loads.
type apiServerCertificate struct {
	files  [3]string // server certificate, private key, optional additional chain
	logger *slog.Logger

	mu   sync.Mutex
	cert *tls.Certificate
	info [3]os.FileInfo
}

func (c *apiServerCertificate) reload() error {
	var info [3]os.FileInfo
	changed := false
	for i, path := range c.files {
		if path == "" {
			continue
		}
		stat, err := os.Stat(path)
		if err != nil {
			return err
		}
		info[i] = stat
		changed = changed || !sameTLSFile(c.info[i], stat)
	}
	if !changed {
		return nil
	}
	cert, err := tls.LoadX509KeyPair(c.files[0], c.files[1])
	if err != nil {
		return err
	}
	if c.files[2] != "" {
		chain, err := os.ReadFile(c.files[2])
		if err != nil {
			return err
		}
		chain = bytes.TrimSpace(chain)
		if len(chain) == 0 {
			return fmt.Errorf("API server CA chain is empty")
		}
		for len(chain) > 0 {
			block, rest := pem.Decode(chain)
			if block == nil || block.Type != "CERTIFICATE" {
				return fmt.Errorf("invalid PEM in the API server CA chain")
			}
			ca, err := x509.ParseCertificate(block.Bytes)
			if err != nil || !ca.IsCA {
				return fmt.Errorf("invalid CA certificate in the API server chain")
			}
			if !slices.ContainsFunc(cert.Certificate, func(der []byte) bool { return bytes.Equal(der, block.Bytes) }) {
				cert.Certificate = append(cert.Certificate, block.Bytes)
			}
			chain = bytes.TrimSpace(rest)
		}
	}
	c.cert = &cert
	c.info = info
	return nil
}

func sameTLSFile(previous, current os.FileInfo) bool {
	return previous != nil && os.SameFile(previous, current) &&
		previous.ModTime() == current.ModTime() && previous.Size() == current.Size()
}

func (c *apiServerCertificate) get(_ *tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.reload(); err != nil {
		c.logger.Warn("failed to reload API server certificate", "error", err)
	}
	return c.cert, nil
}
