package knowledgerepair

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"ai-etl-pipeline/internal/db"
	"ai-etl-pipeline/internal/migrations"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPostgresRepairLifecycle(t *testing.T) {
	pool := repairIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	execute := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	execute(`INSERT INTO tenants (id) VALUES ('alpha'),('beta');
		INSERT INTO knowledge_spaces (tenant_id,id,name) VALUES ('alpha','policies','Policies'),('beta','policies','Policies');
		INSERT INTO documents (tenant_id,doc_id,knowledge_space_id,publication_status)
		VALUES ('alpha','policy','policies','published');
		INSERT INTO ingestion_jobs (tenant_id,doc_id,job_id,event_id,request_signature,task)
		VALUES ('alpha','policy','v1','e1','','{}'),('alpha','policy','v2','e2','','{}');
		INSERT INTO index_manifests (generation_id,tenant_id,document_id,document_version_id,
			chunker_version,embedding_model,vector_dimension,schema_version,collection_version,index_version)
		VALUES ('g1','alpha','policy','v1','c','em',64,'s','cv','iv'),
		       ('g2','alpha','policy','v2','c','em',64,'s','cv','iv');
		INSERT INTO document_releases (tenant_id,document_id,current_version_id,published_version_id,published_generation_id)
		VALUES ('alpha','policy','v1','v1','g1')`)

	store := NewStore(pool)
	id := uuid.NewString()
	item, err := store.Create(ctx, "alpha", Case{ID: id, SpaceID: "policies", Question: "What is the limit?"})
	if err != nil || item.Status != "open" {
		t.Fatalf("create: status %q, error %v", item.Status, err)
	}
	if _, err := store.Get(ctx, "beta", id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-tenant get: %v", err)
	}
	if items, err := store.List(ctx, "beta", "policies", 0); err != nil || len(items) != 0 {
		t.Fatalf("cross-tenant list: %v, error %v", items, err)
	}
	if _, err := store.Begin(ctx, "alpha", id, uuid.NewString(), "verifying", "30"); !errors.Is(err, ErrConflict) {
		t.Fatalf("verification without diagnosis: %v", err)
	}
	if _, err := store.Close(ctx, "alpha", id); !errors.Is(err, ErrConflict) {
		t.Fatalf("close without verification: %v", err)
	}

	expiredRun := uuid.NewString()
	item, err = store.Begin(ctx, "alpha", id, expiredRun, "diagnosing", "")
	if err != nil || item.Status != "diagnosing" {
		t.Fatalf("begin diagnosis: status %q, error %v", item.Status, err)
	}
	if _, err := store.Begin(ctx, "alpha", id, uuid.NewString(), "diagnosing", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("second operation on leased case: %v", err)
	}
	execute(`UPDATE knowledge_repairs SET run_until=now()-interval '1 second' WHERE tenant_id='alpha' AND id=$1`, id)
	if got, err := store.Get(ctx, "alpha", id); err != nil || got.Status != "diagnosis_failed" || got.Error == "" {
		t.Fatalf("interrupted diagnosis: %+v, error %v", got, err)
	}

	runID := uuid.NewString()
	item, err = store.Begin(ctx, "alpha", id, runID, "diagnosing", "")
	if err != nil {
		t.Fatal(err)
	}
	item.Status = "diagnosed"
	item.Diagnosis = &Diagnosis{Disposition: "awaiting_publication", Summary: "Candidate found."}
	item.Evidence = []Evidence{{ID: "search-1", Name: "search", Data: json.RawMessage(`{"hits":[]}`)}}
	if _, err := store.Finish(ctx, "alpha", id, expiredRun, item); !errors.Is(err, ErrConflict) {
		t.Fatalf("old run overwrote current operation: %v", err)
	}
	if saved, err := store.Finish(ctx, "alpha", id, runID, item); err != nil || saved.Diagnosis == nil ||
		len(saved.Evidence) != 1 || !json.Valid(saved.Evidence[0].Data) {
		t.Fatalf("persist diagnosis and evidence: %+v, error %v", saved, err)
	}

	verify := func(version, generation string) {
		t.Helper()
		runID := uuid.NewString()
		item, err := store.Begin(ctx, "alpha", id, runID, "verifying", "30")
		if err != nil || item.Status != "verifying" || item.ExpectedAnswer != "30" {
			t.Fatalf("begin verification: %+v, error %v", item, err)
		}
		item.Status = "verified"
		item.Verification = &Verification{ReleaseRequestID: "release", DocumentID: "policy", DocumentVersionID: version, GenerationID: generation}
		if saved, err := store.Finish(ctx, "alpha", id, runID, item); err != nil || saved.Status != "verified" ||
			saved.Verification == nil || saved.Verification.GenerationID != generation {
			t.Fatalf("finish verification: %+v, error %v", saved, err)
		}
	}
	verify("v1", "g1")
	execute(`UPDATE document_releases SET current_version_id='v2',published_version_id='v2',published_generation_id='g2'
		WHERE tenant_id='alpha' AND document_id='policy'`)
	if _, err := store.Close(ctx, "alpha", id); !errors.Is(err, ErrConflict) {
		t.Fatalf("closed using superseded release: %v", err)
	}
	verify("v2", "g2")
	if item, err := store.Close(ctx, "alpha", id); err != nil || item.Status != "closed" {
		t.Fatalf("close using current release: status %q, error %v", item.Status, err)
	}
	if _, err := store.Begin(ctx, "alpha", id, uuid.NewString(), "diagnosing", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("closed case was reopened: %v", err)
	}
}

func repairIntegrationPool(t *testing.T) *db.Pool {
	t.Helper()
	dsn := os.Getenv("GOVERNANCE_RELEASE_TEST_DSN")
	if dsn == "" {
		t.Skip("set GOVERNANCE_RELEASE_TEST_DSN to run PostgreSQL repair tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	schema := "repair_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = schema
	pg, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	pool := &db.Pool{Pool: pg}
	t.Cleanup(pool.Close)
	if err := migrations.Up(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}
