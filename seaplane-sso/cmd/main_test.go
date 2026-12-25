package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Run the real Lambda loop in a child process. make test-image-sso supplies
// the image's executable instead of re-entering the test binary.
func TestLambdaRuntime(t *testing.T) {
	if os.Getenv("SSO_TEST_CHILD") == "1" {
		main()
		return
	}

	events := []string{
		`{"type":"REQUEST","methodArn":"test","headers":{}}`,
		`{"type":"REQUEST","methodArn":"test","headers":{
            "Authorization":"Bearer synthetic-marker",
            "X-Amz-Caller-Arn":"arn:aws:iam::123456789012:user/alice"
        }}`,
	}
	var mu sync.Mutex
	next := 0
	done := make(chan struct{})
	signalDone := sync.OnceFunc(func() { close(done) })
	runtime := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const path = "/2018-06-01/runtime/invocation/"
		poll := r.Method == http.MethodGet && r.URL.Path == path+"next"
		mu.Lock()
		if next == len(events) {
			mu.Unlock()
			// The final poll confirms the runtime accepted both responses.
			if !poll {
				t.Error("expected another invocation poll")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			signalDone()
			<-r.Context().Done()
			return
		}
		defer mu.Unlock()
		if poll {
			w.Header().Set("Lambda-Runtime-Aws-Request-Id", fmt.Sprint(next))
			w.Header().Set("Lambda-Runtime-Deadline-Ms", fmt.Sprint(time.Now().Add(time.Minute).UnixMilli()))
			if _, err := fmt.Fprintln(w, events[next]); err != nil {
				t.Errorf("write Lambda event %d: %v", next, err)
			}
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || r.Method != http.MethodPost || bytes.Contains(body, []byte("synthetic-marker")) {
			t.Error("unexpected runtime request or credential in response")
		}
		switch next {
		case 0:
			var response struct{ ErrorMessage string }
			if r.URL.Path != path+"0/error" || json.Unmarshal(body, &response) != nil || response.ErrorMessage != "Unauthorized" {
				t.Error("missing credentials should return the gateway Unauthorized error")
			}
		case 1:
			var response struct {
				PrincipalID    string
				PolicyDocument struct {
					Statement []struct{ Effect, Resource string }
				}
				Context json.RawMessage
			}
			if r.URL.Path != path+"1/response" || json.Unmarshal(body, &response) != nil ||
				response.PrincipalID != "unauthenticated" || response.Context != nil {
				t.Error("unexpected denial or identity in response")
			}
			statements := response.PolicyDocument.Statement
			if len(statements) != 1 || statements[0].Effect != "Deny" || statements[0].Resource != "test" {
				t.Error("expected a method-scoped denial")
			}
		}
		w.WriteHeader(http.StatusAccepted)
		next++
	}))
	defer runtime.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	executable := os.Getenv("SSO_TEST_BINARY")
	var args []string
	if executable == "" {
		executable = os.Args[0]
		args = []string{"-test.run=^TestLambdaRuntime$"}
	}
	child := exec.CommandContext(ctx, executable, args...)
	child.Env = []string{
		"SSO_TEST_CHILD=1", "RH_SSO_ENVIRONMENT=stage",
		"AWS_LAMBDA_RUNTIME_API=" + strings.TrimPrefix(runtime.URL, "http://"),
		"AWS_REGION=us-east-1", "AWS_EC2_METADATA_DISABLED=true",
	}
	var logs bytes.Buffer
	child.Stdout, child.Stderr = &logs, &logs
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	exit := make(chan error, 1)
	go func() { exit <- child.Wait() }()
	select {
	case <-done:
		cancel()
		checkRuntimeShutdown(t, ctx, <-exit)
	case err := <-exit:
		t.Fatalf("Lambda exited before processing both events: %v", err)
	}
	if strings.Contains(logs.String(), "synthetic-marker") {
		t.Error("credential in Lambda logs")
	}
}

func checkRuntimeShutdown(t *testing.T, ctx context.Context, err error) {
	t.Helper()
	// CommandContext kills the long-polling runtime on cancellation.
	var exitErr *exec.ExitError
	if !errors.Is(ctx.Err(), context.Canceled) || !errors.As(err, &exitErr) {
		t.Fatalf("unexpected Lambda shutdown: %v (context: %v)", err, ctx.Err())
	}
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok || status.Signal() != syscall.SIGKILL {
		t.Fatalf("unexpected Lambda exit after processing events: %v", err)
	}
}

func TestInvalidConfiguration(t *testing.T) {
	t.Setenv("AWS_CONFIG_FILE", "/dev/null")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/dev/null")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("RH_SSO_ENVIRONMENT", "unknown")
	if _, err := newHandler(t.Context()); err == nil {
		t.Fatal("invalid environment accepted")
	}
}
