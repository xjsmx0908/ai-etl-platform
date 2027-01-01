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
		INSERT INTO users (id,username,password_hash,role,tenant_id)
		VALUES ('22e7f4d7-5265-43df-84a2-1c27bee701bd','reader','','readonly','alpha');
		INSERT INTO knowledge_space_members (tenant_id,space_id,user_id,role)
		VALUES ('alpha','policies','22e7f4d7-5265-43df-84a2-1c27bee701bd','reader');
		INSERT INTO documents (tenant_id,doc_id,knowledge_space_id,publication_status,permission)
		VALUES ('alpha','policy','policies','published','public');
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
	if items, err := store.List(ctx, "beta", "policies", "active", 0); err != nil || len(items) != 0 {
		t.Fatalf("cross-tenant list: %v, error %v", items, err)
	}
	if _, err := store.Begin(ctx, "alpha", id, uuid.NewString(), "verifying", "30", uuid.NewString()); !errors.Is(err, ErrConflict) {
		t.Fatalf("verification without triage: %v", err)
	}
	if _, _, err := store.Close(ctx, "alpha", id, uuid.NewString(), uuid.NewString(), "Confirmed."); !errors.Is(err, ErrConflict) {
		t.Fatalf("close without verification: %v", err)
	}

	expiredRun := uuid.NewString()
	item, err = store.Begin(ctx, "alpha", id, expiredRun, "diagnosing", "", "")
	if err != nil || item.Status != "diagnosing" {
		t.Fatalf("begin diagnosis: status %q, error %v", item.Status, err)
	}
	if _, err := store.Begin(ctx, "alpha", id, uuid.NewString(), "diagnosing", "", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("second operation on leased case: %v", err)
	}
	execute(`UPDATE knowledge_repairs SET run_until=now()-interval '1 second' WHERE tenant_id='alpha' AND id=$1`, id)
	if got, err := store.Get(ctx, "alpha", id); err != nil || got.Status != "diagnosis_failed" || got.Error == "" {
		t.Fatalf("interrupted diagnosis: %+v, error %v", got, err)
	}
	if _, err := store.Finish(ctx, "alpha", id, expiredRun, Case{Status: "diagnosed"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expired diagnosis still wrote results: %v", err)
	}

	runID := uuid.NewString()
	item, err = store.Begin(ctx, "alpha", id, runID, "diagnosing", "", "")
	if err != nil {
		t.Fatal(err)
	}
	item.Status = "diagnosed"
	item.Diagnosis = &Diagnosis{Disposition: "awaiting_publication", Summary: "Candidate found."}
	item.Evidence = []Evidence{{ID: "search-1", Name: "search", Data: json.RawMessage(`{"hits":[]}`)}}
	if _, err := store.Finish(ctx, "alpha", id, expiredRun, item); !errors.Is(err, ErrConflict) {
		t.Fatalf("old run overwrote current operation: %v", err)
	}
	saved, err := store.Finish(ctx, "alpha", id, runID, item)
	if err != nil || saved.Diagnosis == nil ||
		len(saved.Evidence) != 1 || !json.Valid(saved.Evidence[0].Data) {
		t.Fatalf("persist diagnosis and evidence: %+v, error %v", saved, err)
	}
	triage := Triage{ID: uuid.NewString(), Action: ActionRetrieval, Note: "Corrected search settings."}
	if _, changed, err := store.SaveTriage(ctx, "alpha", id, saved.UpdatedAt, triage); err != nil || !changed {
		t.Fatalf("record retrieval triage: changed %v, error %v", changed, err)
	}
	retry := triage
	retry.ID = uuid.NewString()
	if got, changed, err := store.SaveTriage(ctx, "alpha", id, saved.UpdatedAt, retry); err != nil || changed || got.Triage.ID != triage.ID {
		t.Fatalf("retry triage: %+v, changed %v, error %v", got, changed, err)
	}
	retry.Note = "Different action from a stale page."
	if _, _, err := store.SaveTriage(ctx, "alpha", id, saved.UpdatedAt, retry); !errors.Is(err, ErrConflict) {
		t.Fatalf("accepted stale triage: %v", err)
	}
	const subject = "22e7f4d7-5265-43df-84a2-1c27bee701bd"
	execute(`UPDATE knowledge_repairs SET feedback_origin = jsonb_build_object('subject',$2::text,'role','readonly')
		WHERE tenant_id='alpha' AND id=$1`, id, subject)

	verify := func(verifiedSubject, role, version, generation string) string {
		t.Helper()
		runID := uuid.NewString()
		item, err := store.Begin(ctx, "alpha", id, runID, "verifying", "30", triage.ID)
		if err != nil || item.Status != "verifying" || item.ExpectedAnswer != "30" {
			t.Fatalf("begin verification: %+v, error %v", item, err)
		}
		item.Status = "verified"
		item.Verification = &Verification{ID: runID, Subject: verifiedSubject, Role: role,
			Probe: Probe{Citations: []Citation{{DocID: "policy", DocumentVersionID: version, GenerationID: generation}}}}
		if saved, err := store.Finish(ctx, "alpha", id, runID, item); err != nil || saved.Status != "verified" ||
			saved.Verification == nil || saved.Verification.ID != runID || saved.Verification.Citations[0].GenerationID != generation {
			t.Fatalf("finish verification: %+v, error %v", saved, err)
		}
		return runID
	}
	const reason = "The answer now shows the current limit."
	otherSubject := verify(uuid.NewString(), "readonly", "v1", "g1")
	if _, _, err := store.Close(ctx, "alpha", id, triage.ID, otherSubject, reason); !errors.Is(err, ErrConflict) {
		t.Fatalf("closed using a different subject: %v", err)
	}
	firstVerification := verify(subject, "readonly", "v1", "g1")
	if _, err := store.Begin(ctx, "alpha", id, uuid.NewString(), "diagnosing", "", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("diagnosis overwrote a verified repair: %v", err)
	}
	if saved, err := store.Get(ctx, "alpha", id); err != nil || saved.Status != "verified" || saved.Verification.ConfirmationID() != firstVerification {
		t.Fatalf("diagnosis changed a verified repair: %+v, error %v", saved, err)
	}
	execute(`UPDATE document_releases SET current_version_id='v2',published_version_id='v2',published_generation_id='g2'
		WHERE tenant_id='alpha' AND document_id='policy'`)
	if _, _, err := store.Close(ctx, "alpha", id, triage.ID, firstVerification, reason); !errors.Is(err, ErrConflict) {
		t.Fatalf("closed using superseded release: %v", err)
	}
	previousVerification := verify(subject, "readonly", "v2", "g2")
	currentVerification := verify(subject, "readonly", "v2", "g2")
	if _, _, err := store.Close(ctx, "alpha", id, triage.ID, previousVerification, reason); !errors.Is(err, ErrConflict) {
		t.Fatalf("closed using superseded verification for the same release: %v", err)
	}
	execute(`DELETE FROM knowledge_space_members WHERE tenant_id='alpha' AND space_id='policies' AND user_id=$1`, subject)
	if _, _, err := store.Close(ctx, "alpha", id, triage.ID, currentVerification, reason); !errors.Is(err, ErrConflict) {
		t.Fatalf("closed after space membership was revoked: %v", err)
	}
	execute(`INSERT INTO knowledge_space_members (tenant_id,space_id,user_id,role) VALUES ('alpha','policies',$1,'reader')`, subject)
	execute(`UPDATE users SET role='admin' WHERE id=$1`, subject)
	if _, _, err := store.Close(ctx, "alpha", id, triage.ID, currentVerification, reason); !errors.Is(err, ErrConflict) {
		t.Fatalf("closed after requester role changed: %v", err)
	}
	execute(`UPDATE users SET role='readonly' WHERE id=$1`, subject)
	execute(`UPDATE documents SET permission='internal' WHERE doc_id='policy' AND tenant_id='alpha'`)
	if _, _, err := store.Close(ctx, "alpha", id, triage.ID, currentVerification, reason); !errors.Is(err, ErrConflict) {
		t.Fatalf("closed after source permissions narrowed: %v", err)
	}
	execute(`UPDATE documents SET permission='public' WHERE doc_id='policy' AND tenant_id='alpha'`)
	if item, changed, err := store.Close(ctx, "alpha", id, triage.ID, currentVerification, reason); err != nil || !changed || item.Status != "closed" || item.Resolution.Outcome != OutcomeCorrected {
		t.Fatalf("close using current verification: status %q, changed %v, error %v", item.Status, changed, err)
	}
	if item, changed, err := store.Close(ctx, "alpha", id, triage.ID, currentVerification, reason); err != nil || changed || item.Status != "closed" {
		t.Fatalf("retry close: status %q, changed %v, error %v", item.Status, changed, err)
	}
	if _, _, err := store.Close(ctx, "alpha", id, triage.ID, previousVerification, reason); !errors.Is(err, ErrConflict) {
		t.Fatalf("accepted a stale confirmation after close: %v", err)
	}
	if _, err := store.Begin(ctx, "alpha", id, uuid.NewString(), "diagnosing", "", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("closed case was reopened: %v", err)
	}

	legacyID := uuid.NewString()
	legacyTime := "2026-01-01T12:34:56.123456Z"
	execute(`INSERT INTO knowledge_repairs (tenant_id,id,space_id,question,status,verification)
		VALUES ('alpha',$1,'policies','What is the old limit?','verified',
			jsonb_build_object('document_id','policy','document_version_id','v2','generation_id','g2','verified_at',$2::text))`, legacyID, legacyTime)
	if _, _, err := store.Close(ctx, "alpha", legacyID, uuid.NewString(), legacyTime, reason); !errors.Is(err, ErrConflict) {
		t.Fatalf("legacy verification without a subject could be confirmed: %v", err)
	}
	if active, err := store.List(ctx, "alpha", "policies", "active", 0); err != nil || len(active) != 1 || active[0].ID != legacyID {
		t.Fatalf("active case queue: %+v, error %v", active, err)
	}

	historical, err := store.Get(ctx, "alpha", legacyID)
	if err != nil {
		t.Fatal(err)
	}
	waiting := Triage{ID: uuid.NewString(), Action: ActionAwaitingSource, Note: "The official policy is unavailable."}
	historical, changed, err := store.SaveTriage(ctx, "alpha", legacyID, historical.UpdatedAt, waiting)
	if err != nil || !changed || historical.Verification != nil {
		t.Fatalf("set aside legacy verification: %+v, changed %v, error %v", historical, changed, err)
	}
	if _, _, err := store.Close(ctx, "alpha", legacyID, waiting.ID, "", reason); !errors.Is(err, ErrConflict) {
		t.Fatalf("closed while awaiting authoritative source: %v", err)
	}
	if _, err := store.Begin(ctx, "alpha", legacyID, uuid.NewString(), "verifying", "Expected", waiting.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("verified while awaiting authoritative source: %v", err)
	}
	noChange := Triage{ID: uuid.NewString(), Action: ActionNoChange, Note: "Policy owner confirmed the original answer."}
	if _, changed, err := store.SaveTriage(ctx, "alpha", legacyID, historical.UpdatedAt, noChange); err != nil || !changed {
		t.Fatalf("record no-change triage: changed %v, error %v", changed, err)
	}
	if closed, changed, err := store.Close(ctx, "alpha", legacyID, noChange.ID, "", noChange.Note); err != nil || !changed ||
		closed.Status != "closed" || closed.Resolution.Outcome != ActionNoChange {
		t.Fatalf("close without changes: %+v, changed %v, error %v", closed, changed, err)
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
