package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	seaplanedb "github.com/openshift-online/rosa-seaplane-api/seaplane-db"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}

	subcmd := os.Args[1]
	fs := flag.NewFlagSet(subcmd, flag.ExitOnError)
	dsn := fs.String("dsn", os.Getenv("DATABASE_URL"), "PostgreSQL connection string (or DATABASE_URL)")
	crdDir := fs.String("crd-dir", "", "Directory containing generated storage CRD YAML files")
	gvkFlag := fs.String("gvk", "", "Target GVK as group/version/kind (for activate)")
	revision := fs.Int64("revision", 0, "Target schema revision ID (for activate/rollback)")
	_ = fs.Parse(os.Args[2:])

	if *dsn == "" {
		log.Fatal("--dsn or DATABASE_URL is required")
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, *dsn)
	if err != nil {
		log.Fatalf("connect postgres: %v", err)
	}
	defer pool.Close()

	conn, err := pool.Acquire(ctx)
	if err != nil {
		log.Fatalf("acquire conn: %v", err)
	}
	if err := seaplanedb.MigrateStorageSchema(ctx, conn.Conn()); err != nil {
		conn.Release()
		log.Fatalf("migrate schema: %v", err)
	}
	conn.Release()

	switch subcmd {
	case "publish", "sync":
		if *crdDir == "" {
			log.Fatalf("%s requires --crd-dir", subcmd)
		}
		if err := runPublish(ctx, pool, *crdDir, subcmd == "sync"); err != nil {
			log.Fatalf("%s failed: %v", subcmd, err)
		}
	case "activate":
		if *gvkFlag == "" || *revision <= 0 {
			log.Fatal("activate requires --gvk group/version/kind and --revision > 0")
		}
		gvk, err := parseGVK(*gvkFlag)
		if err != nil {
			log.Fatal(err)
		}
		if err := seaplanedb.ActivateStorageSchema(ctx, pool, gvk, *revision, seaplanedb.ActivateStorageSchemaOptions{}); err != nil {
			log.Fatalf("activate %s rev %d: %v", *gvkFlag, *revision, err)
		}
		fmt.Printf("Activated %s -> revision %d\n", *gvkFlag, *revision)
	case "status":
		c, err := pool.Acquire(ctx)
		if err != nil {
			log.Fatalf("acquire conn: %v", err)
		}
		defer c.Release()
		list, err := seaplanedb.ListActiveStorageSchemas(ctx, c.Conn())
		if err != nil {
			log.Fatalf("list active schemas: %v", err)
		}
		for _, s := range list {
			fmt.Printf("%s\trevision=%d\n", s.GVK, s.Revision)
		}
	default:
		usage()
		os.Exit(1)
	}
}

func runPublish(ctx context.Context, pool *pgxpool.Pool, crdDir string, activate bool) error {
	entries, err := os.ReadDir(crdDir)
	if err != nil {
		return fmt.Errorf("read %s: %w", crdDir, err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && (strings.HasSuffix(e.Name(), ".yaml") || strings.HasSuffix(e.Name(), ".yml") || strings.HasSuffix(e.Name(), ".json")) {
			files = append(files, filepath.Join(crdDir, e.Name()))
		}
	}
	sort.Strings(files)
	if len(files) == 0 {
		return fmt.Errorf("no CRD files found in %s", crdDir)
	}

	for _, path := range files {
		raw, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		jsonBytes, err := yaml.YAMLToJSON(raw)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		var crd apiextensionsv1.CustomResourceDefinition
		if err := json.Unmarshal(jsonBytes, &crd); err != nil {
			return fmt.Errorf("unmarshal CRD %s: %w", path, err)
		}
		if len(crd.Spec.Versions) == 0 {
			return fmt.Errorf("CRD %s has no versions", path)
		}
		ver := crd.Spec.Versions[0].Name
		for _, v := range crd.Spec.Versions {
			if v.Storage {
				ver = v.Name
				break
			}
		}
		gvk := schema.GroupVersionKind{Group: crd.Spec.Group, Version: ver, Kind: crd.Spec.Names.Kind}

		c, err := pool.Acquire(ctx)
		if err != nil {
			return err
		}
		rev, err := seaplanedb.PublishStorageSchema(ctx, c.Conn(), gvk, jsonBytes)
		c.Release()
		if err != nil {
			return fmt.Errorf("publish %s: %w", gvk, err)
		}
		fmt.Printf("Published %s/%s/%s -> revision %d\n", gvk.Group, gvk.Version, gvk.Kind, rev)

		if activate {
			if err := seaplanedb.ActivateStorageSchema(ctx, pool, gvk, rev, seaplanedb.ActivateStorageSchemaOptions{}); err != nil {
				return fmt.Errorf("activate %s rev %d: %w", gvk, rev, err)
			}
			fmt.Printf("Activated %s/%s/%s -> revision %d\n", gvk.Group, gvk.Version, gvk.Kind, rev)
		}
	}
	return nil
}

func parseGVK(s string) (schema.GroupVersionKind, error) {
	parts := strings.SplitN(s, "/", 3)
	if len(parts) != 3 || parts[1] == "" || parts[2] == "" {
		return schema.GroupVersionKind{}, fmt.Errorf("invalid --gvk %q: expected group/version/kind", s)
	}
	return schema.GroupVersionKind{Group: parts[0], Version: parts[1], Kind: parts[2]}, nil
}

func usage() {
	fmt.Fprintln(os.Stderr, "Usage: storage-schema-ctl <publish|activate|sync|status> [flags]")
}
