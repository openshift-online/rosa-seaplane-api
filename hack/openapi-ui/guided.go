package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

// The browser supplies form values only. Neither commands, flags, credentials
// nor endpoints can be selected by the request to run a reviewed step.
type guidedInput struct {
	Step       string `json:"step"`
	Name       string `json:"name"`
	Channel    string `json:"channel"`
	OIDC       string `json:"oidc"`
	OIDCUID    string `json:"oidcUID"`
	Prefix     string `json:"prefix"`
	Stack      string `json:"stack"`
	VPC        string `json:"vpc"`
	Subnet     string `json:"subnet"`
	Pool       string `json:"pool"`
	Instance   string `json:"instance"`
	Replicas   int    `json:"replicas"`
	ClusterUID string `json:"clusterUID"`
	PoolUID    string `json:"poolUID"`
	Existing   bool   `json:"existing"`
}

type guidedResult struct {
	Message     string   `json:"message"`
	Ready       bool     `json:"ready"`
	UID         string   `json:"uid,omitempty"`
	VPC         string   `json:"vpc,omitempty"`
	Subnet      string   `json:"subnet,omitempty"`
	Details     []string `json:"details,omitempty"`
	Command     string   `json:"command,omitempty"`
	Ticket      string   `json:"ticket,omitempty"`
	Action      string   `json:"action,omitempty"`
	args        []string
	providerARN string
}

type guidedPlan struct {
	input   guidedInput
	result  guidedResult
	expires time.Time
}

type guidedJob struct {
	Ticket  string    `json:"ticket"`
	Step    string    `json:"step"`
	Started time.Time `json:"started"`
	Done    bool      `json:"done"`
	Output  string    `json:"output"`
	Error   string    `json:"error,omitempty"`
}

type guidedServer struct {
	inspect func(context.Context, guidedInput) (guidedResult, error)
	execute func(context.Context, []string, io.Writer) error
	mu      sync.Mutex
	plans   map[string]guidedPlan
	jobs    map[string]*guidedJob
	active  string
}

func newGuidedServer(s session, cfg aws.Config, signer http.RoundTripper) *guidedServer {
	env := newGuidedEnvironment(s, cfg, signer)
	return &guidedServer{inspect: env.inspect, execute: env.execute, plans: make(map[string]guidedPlan), jobs: make(map[string]*guidedJob)}
}

func guidedJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func guidedDecode(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		http.Error(w, "Invalid guided request.", http.StatusBadRequest)
		return false
	}
	return true
}

func (g *guidedServer) check(w http.ResponseWriter, r *http.Request) {
	var in guidedInput
	if !guidedDecode(w, r, &in) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	result, err := g.inspect(ctx, in)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if len(result.args) > 0 {
		result.Command = displayCommand(append([]string{"rosa"}, result.args...))
		result.Ticket = rand.Text()
		g.mu.Lock()
		for id, plan := range g.plans {
			if time.Now().After(plan.expires) {
				delete(g.plans, id)
			}
		}
		if len(g.plans) >= 32 {
			clear(g.plans)
		}
		g.plans[result.Ticket] = guidedPlan{in, result, time.Now().Add(5 * time.Minute)}
		g.mu.Unlock()
	}
	guidedJSON(w, result)
}

// A ticket is one-shot. The command can outlive a browser refresh, but it never
// schedules another step. A second tab cannot start a simultaneous mutation.
func (g *guidedServer) run(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Ticket string `json:"ticket"`
	}
	if !guidedDecode(w, r, &req) {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	plan, ok := g.plans[req.Ticket]
	if !ok || time.Now().After(plan.expires) || g.active != "" {
		http.Error(w, "This review expired, was already used, or another command is running. Refresh the step.", http.StatusConflict)
		return
	}
	clear(g.plans)
	job := &guidedJob{Ticket: req.Ticket, Step: plan.input.Step, Started: time.Now()}
	g.active = job.Ticket
	for id, previous := range g.jobs {
		if previous.Step == job.Step {
			delete(g.jobs, id)
		}
	}
	g.jobs[job.Ticket] = job
	go g.work(job, plan)
	guidedJSON(w, job)
}

func (g *guidedServer) work(job *guidedJob, plan guidedPlan) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	verify, stop := context.WithTimeout(ctx, 45*time.Second)
	current, err := g.inspect(verify, plan.input)
	stop()
	if err == nil && (!slices.Equal(current.args, plan.result.args) || current.UID != plan.result.UID ||
		!slices.Equal(current.Details, plan.result.Details)) {
		err = errors.New("the resources changed since your review. Refresh before continuing")
	}
	if err == nil {
		err = g.execute(ctx, current.args, &guidedOutput{server: g, job: job})
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err != nil {
		job.Error = err.Error()
	}
	job.Done = true
	g.active = ""
}

func (g *guidedServer) status(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	id := r.URL.Query().Get("ticket")
	if id == "" {
		id = g.active
	}
	if job := g.jobs[id]; job != nil {
		guidedJSON(w, job)
		return
	}
	guidedJSON(w, nil)
}

type guidedOutput struct {
	server *guidedServer
	job    *guidedJob
}

func (o *guidedOutput) Write(p []byte) (int, error) {
	o.server.mu.Lock()
	defer o.server.mu.Unlock()
	const maxOutput = 32 << 10
	o.job.Output += string(p)
	if len(o.job.Output) > maxOutput {
		o.job.Output = o.job.Output[len(o.job.Output)-maxOutput:]
	}
	return len(p), nil
}

var plainArgument = regexp.MustCompile("^[A-Za-z0-9_./:=,+@-]+$")

func displayCommand(args []string) string {
	quoted := make([]string, 0, len(args))
	for _, arg := range args {
		if !plainArgument.MatchString(arg) {
			arg = "'" + strings.ReplaceAll(arg, "'", "'\\''") + "'"
		}
		quoted = append(quoted, arg)
	}
	return strings.Join(quoted, " ")
}

// The shared launchers create temporary profile files. Keep those paths scoped
// to this subshell so other terminals and the user's default profile are untouched.
func accessCommand(s session, path, name string) string {
	lines := []string{"(", "  set -eC", "  umask 077"}
	for _, k := range []string{"AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE"} {
		if value := os.Getenv(k); value != "" {
			lines = append(lines, "  export "+k+"="+displayCommand([]string{value}))
		}
	}
	command := displayCommand([]string{path, "create", "kubeconfig", "--cluster", name,
		"--seaplane-url", s.Target.String(), "--region", s.Region, "--profile", s.Profile})
	file := "kubeconfig." + name
	lines = append(lines, "  "+command+" > "+file, "  oc --kubeconfig "+file+" get nodes", ")")
	return strings.Join(lines, "\n")
}

func cliPath() (string, error) {
	path := os.Getenv("ROSA_CLI_BIN")
	if path == "" {
		path = "../../bin/rosa-seaplane-v2"
	}
	abs, err := filepath.Abs(path)
	if err == nil {
		if file, err := exec.LookPath(abs); err == nil {
			return file, nil
		}
	}
	return "", errors.New("build the Seaplane CLI with make openapi-ui-rosa in rosa-seaplane-api, or set ROSA_CLI_BIN to a compatible binary and restart")
}

// Use the very credentials verified with STS, also for the CLI's separate
// CloudFormation SDK. Do not inherit a developer's OCM login or AWS overrides.
func (e *guidedEnvironment) execute(ctx context.Context, args []string, w io.Writer) error {
	keys, err := e.cfg.Credentials.Retrieve(ctx)
	if err != nil {
		return errors.New("could not refresh the customer credentials. Check the profile and restart")
	}
	cfg := e.cfg
	cfg.Credentials = credentials.NewStaticCredentialsProvider(keys.AccessKeyID, keys.SecretAccessKey, keys.SessionToken)
	id, err := sts.NewFromConfig(cfg, func(o *sts.Options) { o.BaseEndpoint = nil }).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil || aws.ToString(id.Account) != e.s.Account || aws.ToString(id.Arn) != e.s.ARN {
		return errors.New("could not confirm the original AWS caller. Restart the console to verify your identity")
	}
	return runRosa(ctx, args, e.s.Region, keys, w)
}

func runRosa(ctx context.Context, args []string, region string, keys aws.Credentials, w io.Writer) error {
	path, err := cliPath()
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "seaplane-guided-")
	if err != nil {
		return errors.New("cannot create isolated ROSA configuration")
	}
	defer func() { _ = os.RemoveAll(dir) }()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "OCM_CONFIG=" + filepath.Join(dir, "ocm.json"), "NO_COLOR=1",
		"AWS_EC2_METADATA_DISABLED=true", "AWS_IGNORE_CONFIGURED_ENDPOINT_URLS=true",
		"AWS_REGION=" + region, "AWS_DEFAULT_REGION=" + region, "AWS_ACCESS_KEY_ID=" + keys.AccessKeyID,
		"AWS_SECRET_ACCESS_KEY=" + keys.SecretAccessKey, "AWS_SESSION_TOKEN=" + keys.SessionToken}
	// Never expose partial lines that might contain credentials across pipe reads.
	output := &cliOutput{w: w, keys: keys}
	cmd.Stdout = output
	cmd.Stderr = output
	cmd.WaitDelay = 2 * time.Second
	err = cmd.Run()
	output.flush()
	if ctx.Err() != nil {
		return errors.New("ROSA timed out. A remote operation may still finish. Refresh before retrying")
	}
	if err != nil {
		return fmt.Errorf("ROSA failed (%v). Refresh to check for resources created before the failure", err)
	}
	return nil
}

type cliOutput struct {
	w        io.Writer
	keys     aws.Credentials
	pending  []byte
	overflow bool
}

func (o *cliOutput) Write(p []byte) (int, error) {
	for _, b := range p {
		if len(o.pending) < 8192 {
			o.pending = append(o.pending, b)
		} else {
			o.overflow = true
		}
		if b == '\n' || b == '\r' {
			o.flush()
		}
	}
	return len(p), nil
}

func (o *cliOutput) flush() {
	line := string(o.pending)
	if o.overflow {
		line = "[long CLI line omitted]\n"
	}
	for _, key := range []string{o.keys.AccessKeyID, o.keys.SecretAccessKey, o.keys.SessionToken} {
		if key != "" {
			line = strings.ReplaceAll(line, key, "[redacted]")
		}
	}
	_, _ = io.WriteString(o.w, line)
	o.pending = nil
	o.overflow = false
}
