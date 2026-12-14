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
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	seaplanedb "github.com/openshift-online/rosa-seaplane-api/seaplane-db"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime"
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
	crdDir := fs.String("crd-dir", "", "Directory containing CRD YAML files")
	gvkFlag := fs.String("gvk", "", "Target GVK as group/version/kind (for activate)")
	revision := fs.Int64("revision", 0, "Target schema revision ID (for activate/rollback)")
	_ = fs.Parse(os.Args[2:])

	if *dsn == "" {
		log.Fatal("--dsn or DATABASE_URL is required")
	}

	scheme := runtime.NewScheme()
	if err := seaplanev1alpha1.AddToScheme(scheme); err != nil {
		log.Fatalf("register seaplane scheme: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	poolCfg, err := pgxpool.ParseConfig(*dsn)
	if err != nil {
		log.Fatalf("parse postgres DSN: %v", err)
	}
	if poolCfg.ConnConfig.ConnectTimeout == 0 {
		poolCfg.ConnConfig.ConnectTimeout = 15 * time.Second
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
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
		if err := runPublishOrSync(ctx, pool, scheme, *crdDir, subcmd == "sync"); err != nil {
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
		opts := seaplanedb.ActivateStorageSchemaOptions{
			RoundTrips: typedWriterRoundTrips(scheme, gvk),
		}
		if err := seaplanedb.ActivateStorageSchema(ctx, pool, gvk, *revision, opts); err != nil {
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

func runPublishOrSync(ctx context.Context, pool *pgxpool.Pool, scheme *runtime.Scheme, crdDir string, activate bool) error {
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

	var batch []seaplanedb.StorageActivationTarget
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
		rev, changed, err := seaplanedb.PublishStorageSchemaIfChanged(ctx, c.Conn(), gvk, jsonBytes)
		c.Release()
		if err != nil {
			return fmt.Errorf("publish %s: %w", gvk, err)
		}
		if !changed {
			fmt.Printf("Unchanged %s/%s/%s (active revision %d)\n", gvk.Group, gvk.Version, gvk.Kind, rev)
			continue
		}
		fmt.Printf("Published %s/%s/%s -> revision %d\n", gvk.Group, gvk.Version, gvk.Kind, rev)
		batch = append(batch, seaplanedb.StorageActivationTarget{
			GVK:            gvk,
			TargetRevision: rev,
			RoundTrips:     typedWriterRoundTrips(scheme, gvk),
		})
	}

	if !activate || len(batch) == 0 {
		return nil
	}

	// Activate all changed GVKs in a single atomic transaction so a failure on
	// one type leaves every type on its previous active revision.
	if err := seaplanedb.ActivateStorageSchemaBatch(ctx, pool, batch); err != nil {
		return fmt.Errorf("atomic batch activate: %w", err)
	}
	for _, t := range batch {
		fmt.Printf("Activated %s/%s/%s -> revision %d\n", t.GVK.Group, t.GVK.Version, t.GVK.Kind, t.TargetRevision)
	}
	return nil
}

// typedWriterRoundTrips builds spec-update and status-update round-trip checks
// using the real api/v1alpha1 Go struct for gvk, catching cases where typed Go
// unmarshal/marshal turns absent JSON fields into empty values.
func typedWriterRoundTrips(scheme *runtime.Scheme, gvk schema.GroupVersionKind) []seaplanedb.WriterRoundTrip {
	if !scheme.Recognizes(gvk) {
		return nil
	}
	specUpdate := func(storedJSON []byte) ([]byte, error) {
		return typedFieldRoundTrip(scheme, gvk, storedJSON, "spec")
	}
	statusUpdate := func(storedJSON []byte) ([]byte, error) {
		return typedFieldRoundTrip(scheme, gvk, storedJSON, "status")
	}
	return []seaplanedb.WriterRoundTrip{specUpdate, statusUpdate}
}

func typedFieldRoundTrip(scheme *runtime.Scheme, gvk schema.GroupVersionKind, storedJSON []byte, section string) ([]byte, error) {
	obj, err := scheme.New(gvk)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(storedJSON, obj); err != nil {
		return nil, fmt.Errorf("unmarshal typed %s: %w", gvk.Kind, err)
	}
	reencoded, err := json.Marshal(obj)
	if err != nil {
		return nil, fmt.Errorf("marshal typed %s: %w", gvk.Kind, err)
	}

	var storedDoc, typedDoc map[string]json.RawMessage
	if err := json.Unmarshal(storedJSON, &storedDoc); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(reencoded, &typedDoc); err != nil {
		return nil, err
	}
	// Replace only the section this writer owns (spec update keeps stored
	// status; status update keeps stored spec and metadata).
	if val, ok := typedDoc[section]; ok {
		storedDoc[section] = val
	}
	return json.Marshal(storedDoc)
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
