package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/config"
)

type testCertificate struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func makeTestCertificate(t *testing.T, name string, serial int64, ca *testCertificate, usage x509.ExtKeyUsage) testCertificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		Subject:               pkix.Name{CommonName: name},
		DNSNames:              []string{name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature,
	}
	if ca == nil {
		template.IsCA = true
		template.KeyUsage |= x509.KeyUsageCertSign
		ca = &testCertificate{cert: template, key: key}
	} else {
		template.ExtKeyUsage = []x509.ExtKeyUsage{usage}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return testCertificate{cert, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

func (cert testCertificate) write(t *testing.T, certFile, keyFile string) {
	t.Helper()
	key, err := x509.MarshalPKCS8PrivateKey(cert.key)
	if err != nil {
		t.Fatal(err)
	}
	writeTLSFixture(t, certFile, cert.pem)
	writeTLSFixture(t, keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}))
}

func writeTLSFixture(t *testing.T, path string, contents []byte) {
	t.Helper()
	temp := path + ".tmp"
	if err := os.WriteFile(temp, contents, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(temp, path); err != nil {
		t.Fatal(err)
	}
}

func TestAPIMutualTLS(t *testing.T) {
	dir := t.TempDir()
	serverCA := makeTestCertificate(t, "server-ca.test", 1, nil, 0)
	server := makeTestCertificate(t, "backend.test", 2, &serverCA, x509.ExtKeyUsageServerAuth)
	clientCA := makeTestCertificate(t, "client-ca.test", 3, nil, 0)
	gateway := makeTestCertificate(t, "gateway.test", 4, &clientCA, x509.ExtKeyUsageClientAuth)
	otherName := makeTestCertificate(t, "different.test", 5, &clientCA, x509.ExtKeyUsageClientAuth)
	unrelatedCA := makeTestCertificate(t, "unrelated-ca.test", 6, nil, 0)
	unrelated := makeTestCertificate(t, "gateway.test", 7, &unrelatedCA, x509.ExtKeyUsageClientAuth)
	pin := sha256.Sum256(clientCA.pem)
	cfg := config.APITLSConfig{
		CertFile:           filepath.Join(dir, "server.pem"),
		KeyFile:            filepath.Join(dir, "server.key"),
		ServerCAFile:       filepath.Join(dir, "server-ca.pem"),
		ClientCAFile:       filepath.Join(dir, "client-ca.pem"),
		ClientCASHA256:     hex.EncodeToString(pin[:]),
		ClientAllowedNames: []string{"gateway.test"},
	}
	logger := slog.New(slog.DiscardHandler)
	server.write(t, cfg.CertFile, cfg.KeyFile)
	writeTLSFixture(t, cfg.ServerCAFile, serverCA.pem)
	writeTLSFixture(t, cfg.ClientCAFile, clientCA.pem)

	tlsConfig, err := newAPITLSConfig(cfg, logger)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	ts.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelDebug)
	ts.TLS = tlsConfig
	ts.StartTLS()
	t.Cleanup(ts.Close)

	roots := x509.NewCertPool()
	roots.AddCert(serverCA.cert)
	request := func(client *testCertificate) (*http.Response, error) {
		cl := &tls.Config{RootCAs: roots, ServerName: "backend.test", MinVersion: tls.VersionTLS12}
		if client != nil {
			cl.Certificates = []tls.Certificate{{Certificate: [][]byte{client.cert.Raw}, PrivateKey: client.key}}
		}
		transport := &http.Transport{TLSClientConfig: cl, DisableKeepAlives: true}
		defer transport.CloseIdleConnections()
		res, err := (&http.Client{Transport: transport, Timeout: 3 * time.Second}).Get(ts.URL)
		if res != nil {
			_ = res.Body.Close()
		}
		return res, err
	}

	for _, tc := range []struct {
		name   string
		client *testCertificate
		pass   bool
	}{
		{"verified gateway", &gateway, true},
		{"missing certificate", nil, false},
		{"unrelated authority", &unrelated, false},
		{"unapproved certificate name", &otherName, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := request(tc.client)
			if tc.pass {
				if err != nil || res.StatusCode != http.StatusNoContent {
					t.Fatalf("expected successful authenticated connection: %v, %v", res, err)
				}
				if got := res.TLS.PeerCertificates; len(got) != 2 || !got[1].Equal(serverCA.cert) {
					t.Fatal("server CA chain was not presented")
				}
			} else if err == nil {
				t.Fatalf("unverified client reached HTTP: %d", res.StatusCode)
			}
		})
	}

	t.Run("server certificate rotation and pinned client CA", func(t *testing.T) {
		rotated := makeTestCertificate(t, "backend.test", 8, &serverCA, x509.ExtKeyUsageServerAuth)
		writeTLSFixture(t, cfg.CertFile, rotated.pem)
		res, err := request(&gateway)
		if err != nil || !res.TLS.PeerCertificates[0].Equal(server.cert) {
			t.Fatalf("expected the last matching key pair during rotation: %v", err)
		}

		rotated.write(t, cfg.CertFile, cfg.KeyFile)
		writeTLSFixture(t, cfg.ClientCAFile, unrelatedCA.pem)
		res, err = request(&gateway)
		if err != nil || !res.TLS.PeerCertificates[0].Equal(rotated.cert) {
			t.Fatalf("expected the rotated server certificate: %v", err)
		}
		if _, err := request(&unrelated); err == nil {
			t.Fatal("a client CA change took effect without a restart")
		}
		if _, err := newAPITLSConfig(cfg, logger); err == nil {
			t.Fatal("expected startup to reject the modified CA file")
		}
	})
}

func TestAPIMutualTLSRequiresCompleteConfiguration(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	if got, err := newAPITLSConfig(config.APITLSConfig{}, logger); got != nil || err != nil {
		t.Fatalf("zero config must allow local HTTP: %v, %v", got, err)
	}
	if _, err := newAPITLSConfig(config.APITLSConfig{CertFile: "test.pem"}, logger); err == nil {
		t.Fatal("partial configuration must fail at startup")
	}
}
