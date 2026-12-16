package upgradelab

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os/exec"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type localServices struct {
	engine string
	logger *slog.Logger
	names  []string
	dsn    string
	dynamo *dynamodb.Client
}

func (services *localServices) start(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	id := uuid.NewString()[:8]
	password := rand.Text()
	pg, err := services.runContainer(ctx, "upgrade-lab-pg-"+id, "5432",
		"-e", "POSTGRES_DB=upgrade_lab", "-e", "POSTGRES_USER=upgrade_lab", "-e", "POSTGRES_PASSWORD="+password,
		"docker.io/library/postgres:17-alpine")
	if err != nil {
		return err
	}
	services.dsn = "postgres://" + url.UserPassword("upgrade_lab", password).String() + "@" + pg + "/upgrade_lab?sslmode=disable"
	endpoint, err := services.runContainer(ctx, "upgrade-lab-dynamo-"+id, "8000",
		"public.ecr.aws/aws-dynamodb-local/aws-dynamodb-local:latest")
	if err != nil {
		return err
	}
	services.dynamo = dynamodb.NewFromConfig(aws.Config{
		Region: "us-east-1", Credentials: credentials.NewStaticCredentialsProvider(rand.Text(), rand.Text(), ""),
		BaseEndpoint: aws.String("http://" + endpoint),
	}, func(o *dynamodb.Options) { o.RetryMaxAttempts = 2 })
	if err := waitReady(ctx, func(ctx context.Context) error {
		conn, err := pgx.Connect(ctx, services.dsn)
		if err != nil {
			return err
		}
		return conn.Close(ctx)
	}); err != nil {
		return fmt.Errorf("wait for Postgres: %w", err)
	}
	if err := waitReady(ctx, func(ctx context.Context) error {
		_, err := services.dynamo.ListTables(ctx, &dynamodb.ListTablesInput{})
		return err
	}); err != nil {
		return fmt.Errorf("wait for DynamoDB Local: %w", err)
	}
	return nil
}

func waitReady(ctx context.Context, check func(context.Context) error) error {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		attempt, cancel := context.WithTimeout(ctx, time.Second)
		err := check(attempt)
		cancel()
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %w", ctx.Err(), err)
		case <-ticker.C:
		}
	}
}

func (services *localServices) runContainer(ctx context.Context, name, port string, options ...string) (string, error) {
	if err := services.startContainer(ctx, name, append([]string{"-p", "127.0.0.1::" + port}, options...)...); err != nil {
		return "", err
	}
	out, err := exec.CommandContext(ctx, services.engine, "port", name, port+"/tcp").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("get port for %s: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	endpoint := strings.TrimSpace(string(out))
	host, value, err := net.SplitHostPort(endpoint)
	if err != nil || host != "127.0.0.1" {
		return "", fmt.Errorf("%s returned an unexpected port mapping %q", name, endpoint)
	}
	return net.JoinHostPort(host, value), nil
}

func (services *localServices) startContainer(ctx context.Context, name string, options ...string) error {
	args := append([]string{"run", "-d", "--rm", "--name", name}, options...)
	services.names = append(services.names, name)
	if out, err := exec.CommandContext(ctx, services.engine, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("start %s: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (services *localServices) close() {
	for _, name := range services.names {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		args := []string{"rm", "-f", name}
		if output, err := exec.CommandContext(ctx, services.engine, args...).CombinedOutput(); err != nil {
			services.logger.Warn("Remove lab container", "container", name, "error", err, "output", strings.TrimSpace(string(output)))
		}
		cancel()
	}
}
