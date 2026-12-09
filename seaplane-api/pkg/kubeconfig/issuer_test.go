package kubeconfig

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
)

func TestParseMinters(t *testing.T) {
	got, err := ParseMinters(" mc01=https://mint.example.com/ ,mc02=https://other.example.com ")
	if err != nil {
		t.Fatal(err)
	}
	if got["mc01"] != "https://mint.example.com" || got["mc02"] != "https://other.example.com" {
		t.Fatalf("parsed %#v", got)
	}
	if _, err := ParseMinters("mc01=http://mint.example.com"); err == nil {
		t.Fatal("http URL was accepted")
	}
}

func TestSigV4Issuer_WhenMinterSucceeds_ItShouldReturnTheKubeconfig(t *testing.T) {
	const token = "one-hour-token"
	var gotBody mintRequest
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v0/kubeconfig-mint" {
			t.Errorf("path %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") == "" {
			t.Error("request was not signed")
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &gotBody); err != nil {
			t.Error(err)
		}
		_ = json.NewEncoder(w).Encode(mintResponse{Kubeconfig: "token: " + token})
	}))
	defer srv.Close()

	issuer, err := NewSigV4Issuer(aws.Config{
		Region:      "us-east-1",
		Credentials: credentials.NewStaticCredentialsProvider("AKID", "SECRET", "TOKEN"),
	}, map[string]string{"mc01": srv.URL}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	// The test server is http. ParseMinters requires https; the issuer itself only joins the URL.
	out, err := issuer.Issue(context.Background(), "mc01", "cluster-abc", "demo-admin-kubeconfig")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, token) {
		t.Fatalf("response %q", out)
	}
	if gotBody.Namespace != "cluster-abc" || gotBody.Secret != "demo-admin-kubeconfig" {
		t.Fatalf("request %#v", gotBody)
	}
}

func TestSigV4Issuer_WhenMinterStalls_ItShouldHonorTheDeadline(t *testing.T) {
	orig := mintTimeout
	mintTimeout = 200 * time.Millisecond
	t.Cleanup(func() { mintTimeout = orig })

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-r.Context().Done():
		case <-timer.C:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()
	issuer, err := NewSigV4Issuer(aws.Config{
		Region:      "us-east-1",
		Credentials: credentials.NewStaticCredentialsProvider("AKID", "SECRET", "TOKEN"),
	}, map[string]string{"mc01": srv.URL}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err = issuer.Issue(context.Background(), "mc01", "cluster-abc", "demo-admin-kubeconfig")
	if err == nil {
		t.Fatal("stalled minter returned a kubeconfig")
	}
	if time.Since(started) > 2*time.Second {
		t.Fatalf("mint waited %s", time.Since(started))
	}
}

func TestSigV4Issuer_WhenManagementClusterIsUnknown_ItShouldFailWithoutABody(t *testing.T) {
	issuer, err := NewSigV4Issuer(aws.Config{
		Region:      "us-east-1",
		Credentials: credentials.NewStaticCredentialsProvider("AKID", "SECRET", "TOKEN"),
	}, map[string]string{"mc01": "https://mint.example.com"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = issuer.Issue(context.Background(), "mc02", "cluster-abc", "demo-admin-kubeconfig")
	if err == nil || strings.Contains(err.Error(), "token") {
		t.Fatalf("error %v", err)
	}
}
