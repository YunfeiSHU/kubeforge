package persistence

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/kubeforge/k8s-dev-agent/internal/config"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
)

func openTestStore(t *testing.T) (*Store, *gorm.DB) {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "incident.db")
	db, err := OpenDB(config.DatabaseConfig{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("open sqlite file db: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	return NewStore(db), db
}

func TestDisabledPolicyStaysDisabledOnInsert(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()
	repo := PolicyRepo{Store: store}
	for _, enabled := range []bool{false, true} {
		name := fmt.Sprintf("policy-%v", enabled)
		if err := repo.Create(ctx, &domain.PolicyRule{ID: name, Name: name, RuleType: "allowed_registry", Enabled: enabled}); err != nil {
			t.Fatal(err)
		}
	}
	active, err := repo.ListEnabled(ctx)
	if err != nil || len(active) != 1 || active[0].ID != "policy-true" {
		t.Fatalf("wrong active policies: %v, %v", active, err)
	}
}
func TestApprovalStatusCASConcurrentRace(t *testing.T) {
	store, db := openTestStore(t)
	ctx := context.Background()
	repo := ApprovalRepo{Store: store}

	req, err := repo.UpsertByRunStep(ctx, &domain.ApprovalRequest{
		ID:        "apr-race",
		SessionID: "sess-race",
		ClusterID: "cluster-1",
		RunID:     "run-race",
		StepSeq:   1,
		Action:    "k8s_apply_manifest",
		Status:    domain.ApprovalPending,
	})
	if err != nil {
		t.Fatalf("create approval: %v", err)
	}
	if req.Version != 1 {
		t.Fatalf("expected initial version 1, got %d", req.Version)
	}

	const workers = 10
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make(chan error, workers)
	successes := make(chan *domain.ApprovalRequest, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			updated, err := repo.TransitionStatusCAS(
				ctx, req.ID, 1,
				domain.ApprovalPending, domain.ApprovalExecuting,
				domain.ApprovalTransitionPatch{ExecutionOutput: fmt.Sprintf("worker-%d", idx)},
			)
			if err != nil {
				results <- err
				return
			}
			successes <- updated
			results <- nil
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)
	close(successes)

	successCount := 0
	conflictCount := 0
	for err := range results {
		switch {
		case err == nil:
			successCount++
		case errors.Is(err, domain.ErrConflict):
			conflictCount++
		default:
			t.Fatalf("unexpected CAS error: %v", err)
		}
	}
	if successCount != 1 {
		t.Fatalf("expected exactly 1 CAS success, got %d", successCount)
	}
	if conflictCount != workers-1 {
		t.Fatalf("expected %d conflicts, got %d", workers-1, conflictCount)
	}

	for updated := range successes {
		if updated.Status != domain.ApprovalExecuting {
			t.Fatalf("expected executing status, got %s", updated.Status)
		}
		if updated.Version != 2 {
			t.Fatalf("expected version 2, got %d", updated.Version)
		}
	}

	var stored ApprovalModel
	if err := db.First(&stored, "id = ?", req.ID).Error; err != nil {
		t.Fatalf("reload approval: %v", err)
	}
	if stored.Status != string(domain.ApprovalExecuting) {
		t.Fatalf("expected db status executing, got %s", stored.Status)
	}
	if stored.Version != 2 {
		t.Fatalf("expected db version 2, got %d", stored.Version)
	}
}

func TestApprovalUpsertIdempotencyAndExpiry(t *testing.T) {
	store, db := openTestStore(t)
	ctx := context.Background()
	repo := ApprovalRepo{Store: store}

	// Same (run_id, step_seq) is idempotent and returns the original approval.
	first, err := repo.UpsertByRunStep(ctx, &domain.ApprovalRequest{
		ID:        "apr-idem-1",
		SessionID: "sess-idem",
		ClusterID: "cluster-1",
		RunID:     "run-idem",
		StepSeq:   1,
		Action:    "k8s_apply_manifest",
		Summary:   "first summary",
		Status:    domain.ApprovalPending,
	})
	if err != nil {
		t.Fatalf("first upsert: %v", err)
	}
	second, err := repo.UpsertByRunStep(ctx, &domain.ApprovalRequest{
		ID:        "apr-idem-2",
		SessionID: "sess-idem",
		ClusterID: "cluster-1",
		RunID:     "run-idem",
		StepSeq:   1,
		Action:    "k8s_apply_manifest",
		Summary:   "second summary",
		Status:    domain.ApprovalPending,
	})
	if err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("expected idempotent approval ID %s, got %s", first.ID, second.ID)
	}
	if second.Summary != "first summary" {
		t.Fatalf("expected existing summary preserved, got %q", second.Summary)
	}
	var runStepCount int64
	if err := db.Model(&ApprovalModel{}).Where("run_id = ? AND step_seq = ?", "run-idem", 1).Count(&runStepCount).Error; err != nil {
		t.Fatalf("count run step approvals: %v", err)
	}
	if runStepCount != 1 {
		t.Fatalf("expected 1 approval for (run,step), got %d", runStepCount)
	}

	// Legacy approvals with empty run_id must not collide under the composite unique index.
	legacy1, err := repo.UpsertByRunStep(ctx, &domain.ApprovalRequest{
		ID:        "apr-legacy-1",
		SessionID: "sess-legacy",
		ClusterID: "cluster-1",
		Action:    "k8s_apply_manifest",
		Summary:   "legacy one",
		Status:    domain.ApprovalPending,
	})
	if err != nil {
		t.Fatalf("legacy upsert 1: %v", err)
	}
	legacy2, err := repo.UpsertByRunStep(ctx, &domain.ApprovalRequest{
		ID:        "apr-legacy-2",
		SessionID: "sess-legacy",
		ClusterID: "cluster-1",
		Action:    "k8s_apply_manifest",
		Summary:   "legacy two",
		Status:    domain.ApprovalPending,
	})
	if err != nil {
		t.Fatalf("legacy upsert 2: %v", err)
	}
	if legacy1.ID == legacy2.ID {
		t.Fatalf("expected two distinct legacy approvals, got %s", legacy1.ID)
	}
	var legacyCount int64
	if err := db.Model(&ApprovalModel{}).Where("run_id IS NULL").Count(&legacyCount).Error; err != nil {
		t.Fatalf("count legacy null run approvals: %v", err)
	}
	if legacyCount != 2 {
		t.Fatalf("expected 2 legacy approvals with NULL run_id, got %d", legacyCount)
	}

	// Expired approval refuses CAS transitions with ErrApprovalExpired.
	past := time.Now().UTC().Add(-time.Minute)
	expired, err := repo.UpsertByRunStep(ctx, &domain.ApprovalRequest{
		ID:        "apr-expired",
		SessionID: "sess-exp",
		ClusterID: "cluster-1",
		RunID:     "run-expired",
		StepSeq:   1,
		Action:    "k8s_apply_manifest",
		Status:    domain.ApprovalPending,
		ExpiresAt: &past,
	})
	if err != nil {
		t.Fatalf("create expired approval: %v", err)
	}
	if _, err := repo.TransitionStatusCAS(ctx, expired.ID, 1, domain.ApprovalPending, domain.ApprovalExecuting, domain.ApprovalTransitionPatch{}); !errors.Is(err, domain.ErrApprovalExpired) {
		t.Fatalf("expected ErrApprovalExpired, got %v", err)
	}
	stillPending, err := repo.GetByID(ctx, expired.ID)
	if err != nil {
		t.Fatalf("reload expired approval: %v", err)
	}
	if stillPending.Status != domain.ApprovalPending || stillPending.Version != 1 {
		t.Fatalf("expired transition mutated approval: status=%s version=%d", stillPending.Status, stillPending.Version)
	}

	future := time.Now().UTC().Add(time.Hour)
	stillValid, err := repo.UpsertByRunStep(ctx, &domain.ApprovalRequest{
		ID:        "apr-still-valid",
		SessionID: "sess-exp",
		ClusterID: "cluster-1",
		RunID:     "run-valid",
		StepSeq:   1,
		Action:    "k8s_apply_manifest",
		Status:    domain.ApprovalPending,
		ExpiresAt: &future,
	})
	if err != nil {
		t.Fatalf("create valid approval: %v", err)
	}

	// ExpirePending batch-updates only expired pending approvals.
	expiredCount, err := repo.ExpirePending(ctx, time.Now().UTC())
	if err != nil {
		t.Fatalf("expire pending: %v", err)
	}
	if expiredCount != 1 {
		t.Fatalf("expected 1 expired approval, got %d", expiredCount)
	}
	expiredAfter, err := repo.GetByID(ctx, expired.ID)
	if err != nil {
		t.Fatalf("reload expired approval after sweep: %v", err)
	}
	if expiredAfter.Status != domain.ApprovalExpired {
		t.Fatalf("expected expired status, got %s", expiredAfter.Status)
	}
	if expiredAfter.Version != 2 {
		t.Fatalf("expected expired version 2, got %d", expiredAfter.Version)
	}
	validAfter, err := repo.GetByID(ctx, stillValid.ID)
	if err != nil {
		t.Fatalf("reload valid approval: %v", err)
	}
	if validAfter.Status != domain.ApprovalPending {
		t.Fatalf("expected valid approval to stay pending, got %s", validAfter.Status)
	}

	if _, err := repo.TransitionStatusCAS(ctx, "missing-approval", 1, domain.ApprovalPending, domain.ApprovalExecuting, domain.ApprovalTransitionPatch{}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing approval, got %v", err)
	}
}

func TestInFlightRunDeduplication(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()
	repo := RunRepo{Store: store}

	base := func(id string) *domain.AgentRun {
		return &domain.AgentRun{
			ID:         id,
			SessionID:  "sess-run",
			ClusterID:  "cluster-1",
			Namespace:  "default",
			TargetKind: "Deployment",
			TargetName: "web",
			UserPrompt: "pods crashing",
			Status:     domain.RunQueued,
		}
	}

	created, dedup, err := repo.CreateOrFindActive(ctx, base("run-1"))
	if err != nil {
		t.Fatalf("create run-1: %v", err)
	}
	if dedup {
		t.Fatalf("expected first run to be newly created")
	}
	if created.ID != "run-1" || created.Version != 1 {
		t.Fatalf("unexpected created run: id=%s version=%d", created.ID, created.Version)
	}

	reused, dedup, err := repo.CreateOrFindActive(ctx, base("run-2"))
	if err != nil {
		t.Fatalf("dedupe run-2: %v", err)
	}
	if !dedup || reused.ID != "run-1" {
		t.Fatalf("expected run-1 reused with deduplicated=true, got id=%s dedup=%v", reused.ID, dedup)
	}

	// Active run in waiting_approval is still considered in-flight.
	if _, err := repo.UpdateStatusCAS(ctx, "run-1", 1, domain.RunQueued, domain.RunWaitingApproval, domain.RunStatusPatch{}); err != nil {
		t.Fatalf("move run-1 to waiting_approval: %v", err)
	}
	waited, dedup, err := repo.CreateOrFindActive(ctx, base("run-wait"))
	if err != nil {
		t.Fatalf("dedupe waiting approval: %v", err)
	}
	if !dedup || waited.ID != "run-1" {
		t.Fatalf("expected waiting_approval run-1 reused, got id=%s dedup=%v", waited.ID, dedup)
	}

	// Finishing the run releases the dedupe slot.
	finishedAt := time.Now().UTC()
	done, err := repo.UpdateStatusCAS(ctx, "run-1", 2, domain.RunWaitingApproval, domain.RunSucceeded, domain.RunStatusPatch{
		FinishedAt: &finishedAt,
	})
	if err != nil {
		t.Fatalf("finish run-1: %v", err)
	}
	if done.Status != domain.RunSucceeded || done.Version != 3 || done.FinishedAt == nil {
		t.Fatalf("unexpected finished run: %+v", done)
	}

	next, dedup, err := repo.CreateOrFindActive(ctx, base("run-3"))
	if err != nil {
		t.Fatalf("create run-3 after completion: %v", err)
	}
	if dedup || next.ID != "run-3" {
		t.Fatalf("expected new run-3 after completion, got id=%s dedup=%v", next.ID, dedup)
	}

	// Different target creates a separate run.
	other := base("run-other")
	other.TargetName = "api"
	otherRun, dedup, err := repo.CreateOrFindActive(ctx, other)
	if err != nil {
		t.Fatalf("create other target: %v", err)
	}
	if dedup || otherRun.ID != "run-other" {
		t.Fatalf("expected separate run for different target, got id=%s dedup=%v", otherRun.ID, dedup)
	}

	// Empty target kind/name must never be merged.
	emptyTarget1 := base("run-empty-1")
	emptyTarget1.TargetKind = ""
	emptyTarget1.TargetName = ""
	emptyTarget2 := base("run-empty-2")
	emptyTarget2.TargetKind = ""
	emptyTarget2.TargetName = ""
	if r1, dedup, err := repo.CreateOrFindActive(ctx, emptyTarget1); err != nil || dedup || r1.ID != "run-empty-1" {
		t.Fatalf("expected empty target run 1 created, id=%v dedup=%v err=%v", r1, dedup, err)
	}
	if r2, dedup, err := repo.CreateOrFindActive(ctx, emptyTarget2); err != nil || dedup || r2.ID != "run-empty-2" {
		t.Fatalf("expected empty target run 2 created, id=%v dedup=%v err=%v", r2, dedup, err)
	}

	// Metrics update and list/read helpers.
	if err := repo.UpdateMetrics(ctx, "run-1", 1200, 300, 100, 0.0123); err != nil {
		t.Fatalf("update metrics: %v", err)
	}
	reloaded, err := repo.GetByID(ctx, "run-1")
	if err != nil {
		t.Fatalf("get run-1: %v", err)
	}
	if reloaded.InputTokens != 1200 || reloaded.OutputTokens != 300 || reloaded.CachedTokens != 100 || reloaded.EstimatedCostUSD != 0.0123 {
		t.Fatalf("unexpected metrics: %+v", reloaded)
	}
	bySession, err := repo.ListBySession(ctx, "sess-run")
	if err != nil {
		t.Fatalf("list by session: %v", err)
	}
	if len(bySession) != 5 {
		t.Fatalf("expected 5 runs in session, got %d", len(bySession))
	}
	all, err := repo.List(ctx)
	if err != nil {
		t.Fatalf("list runs: %v", err)
	}
	if len(all) != 5 {
		t.Fatalf("expected 5 total runs, got %d", len(all))
	}
	// CAS with stale version must fail with ErrConflict.
	if _, err := repo.UpdateStatusCAS(ctx, "run-1", 1, domain.RunSucceeded, domain.RunFailed, domain.RunStatusPatch{}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected ErrConflict on stale run CAS, got %v", err)
	}
	if _, err := repo.UpdateStatusCAS(ctx, "does-not-exist", 1, domain.RunQueued, domain.RunRunning, domain.RunStatusPatch{}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected ErrNotFound on missing run CAS, got %v", err)
	}
}

func TestRunEventReplayAfterLastEventID(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()
	repo := RunEventRepo{Store: store}

	seqs := make([]int64, 0, 5)
	eventTypes := []string{"status", "preflight", "token", "tool_start", "done"}
	for i, eventType := range eventTypes {
		ev := &domain.RunEvent{
			RunID:       "run-events",
			EventType:   eventType,
			PayloadJSON: fmt.Sprintf(`{"index":%d}`, i),
		}
		seq, err := repo.Append(ctx, ev)
		if err != nil {
			t.Fatalf("append event %d: %v", i, err)
		}
		if seq <= 0 {
			t.Fatalf("expected positive seq, got %d", seq)
		}
		if i > 0 && seq <= seqs[i-1] {
			t.Fatalf("expected strictly increasing seq, prev=%d curr=%d", seqs[i-1], seq)
		}
		seqs = append(seqs, seq)
	}
	// Noise from another run must not leak into replay.
	if _, err := repo.Append(ctx, &domain.RunEvent{RunID: "other-run", EventType: "status", PayloadJSON: `{}`}); err != nil {
		t.Fatalf("append other run event: %v", err)
	}

	replayed, err := repo.ListAfterSeq(ctx, "run-events", seqs[1])
	if err != nil {
		t.Fatalf("list after seq: %v", err)
	}
	if len(replayed) != 3 {
		t.Fatalf("expected 3 events after seq %d, got %d", seqs[1], len(replayed))
	}
	for i, ev := range replayed {
		if ev.Seq != seqs[i+2] {
			t.Fatalf("expected seq %d at position %d, got %d", seqs[i+2], i, ev.Seq)
		}
		if ev.EventType != eventTypes[i+2] {
			t.Fatalf("expected event type %s, got %s", eventTypes[i+2], ev.EventType)
		}
		if ev.RunID != "run-events" {
			t.Fatalf("unexpected run_id %s", ev.RunID)
		}
	}
	allEvents, err := repo.ListAfterSeq(ctx, "run-events", 0)
	if err != nil {
		t.Fatalf("list all events: %v", err)
	}
	if len(allEvents) != 5 {
		t.Fatalf("expected 5 events from zero cursor, got %d", len(allEvents))
	}
}

func TestSQLCheckPointStore(t *testing.T) {
	store, db := openTestStore(t)
	ctx := context.Background()
	cp := NewSQLCheckPointStore(store)

	// Set + Get.
	if err := cp.Set(ctx, "cp-1", []byte("payload-v1")); err != nil {
		t.Fatalf("set cp-1: %v", err)
	}
	got, ok, err := cp.Get(ctx, "cp-1")
	if err != nil || !ok || string(got) != "payload-v1" {
		t.Fatalf("get cp-1: got=%q ok=%v err=%v", got, ok, err)
	}

	// Overwrite uses atomic upsert (single row, latest payload).
	if err := cp.Set(ctx, "cp-1", []byte("payload-v2")); err != nil {
		t.Fatalf("overwrite cp-1: %v", err)
	}
	got, ok, err = cp.Get(ctx, "cp-1")
	if err != nil || !ok || string(got) != "payload-v2" {
		t.Fatalf("get overwritten cp-1: got=%q ok=%v err=%v", got, ok, err)
	}
	var rowCount int64
	if err := db.Model(&AgentCheckpointModel{}).Where("checkpoint_id = ?", "cp-1").Count(&rowCount).Error; err != nil {
		t.Fatalf("count cp-1: %v", err)
	}
	if rowCount != 1 {
		t.Fatalf("expected single upserted checkpoint row, got %d", rowCount)
	}

	// Missing key returns (nil, false, nil).
	if got, ok, err := cp.Get(ctx, "does-not-exist"); err != nil || ok || got != nil {
		t.Fatalf("expected missing checkpoint miss, got=%v ok=%v err=%v", got, ok, err)
	}

	// TTL expiry returns a miss and DeleteExpired reclaims expired rows.
	if err := cp.SetWithTTL(ctx, "cp-exp-1", "run-exp-1", []byte("ephemeral-1"), 30*time.Millisecond); err != nil {
		t.Fatalf("set cp-exp-1: %v", err)
	}
	if err := cp.SetWithTTL(ctx, "cp-exp-2", "run-exp-2", []byte("ephemeral-2"), 30*time.Millisecond); err != nil {
		t.Fatalf("set cp-exp-2: %v", err)
	}
	if got, ok, err := cp.Get(ctx, "cp-exp-1"); err != nil || !ok || string(got) != "ephemeral-1" {
		t.Fatalf("expected cp-exp-1 present before expiry, got=%q ok=%v err=%v", got, ok, err)
	}
	var stored AgentCheckpointModel
	if err := db.First(&stored, "checkpoint_id = ?", "cp-exp-1").Error; err != nil {
		t.Fatalf("reload cp-exp-1: %v", err)
	}
	if stored.RunID != "run-exp-1" {
		t.Fatalf("expected run_id run-exp-1, got %q", stored.RunID)
	}
	time.Sleep(80 * time.Millisecond)

	if got, ok, err := cp.Get(ctx, "cp-exp-1"); err != nil || ok || got != nil {
		t.Fatalf("expected expired checkpoint miss, got=%v ok=%v err=%v", got, ok, err)
	}
	deleted, err := cp.DeleteExpired(ctx)
	if err != nil {
		t.Fatalf("delete expired: %v", err)
	}
	if deleted != 2 {
		t.Fatalf("expected 2 expired checkpoints deleted, got %d", deleted)
	}
	var expiredRows int64
	if err := db.Model(&AgentCheckpointModel{}).Where("checkpoint_id IN ?", []string{"cp-exp-1", "cp-exp-2"}).Count(&expiredRows).Error; err != nil {
		t.Fatalf("count expired rows: %v", err)
	}
	if expiredRows != 0 {
		t.Fatalf("expected expired rows removed, got %d", expiredRows)
	}
	// Non-expired checkpoint remains readable after sweep.
	got, ok, err = cp.Get(ctx, "cp-1")
	if err != nil || !ok || string(got) != "payload-v2" {
		t.Fatalf("expected cp-1 retained, got=%q ok=%v err=%v", got, ok, err)
	}
}

func TestTraceSpanTreeAndStructuredRunbook(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()
	spanRepo := TraceSpanRepo{Store: store}

	base := time.Now().UTC().Truncate(time.Millisecond)
	spans := []*domain.TraceSpan{
		{
			SpanID:       "span-tool",
			TraceID:      "trace-1",
			ParentSpanID: "span-node",
			RunID:        "run-trace",
			Kind:         "tool",
			Name:         "k8s_get_pods",
			Status:       "ok",
			LatencyMs:    42,
			AttrsJSON:    `{"tool":"k8s_get_pods"}`,
			StartedAt:    base.Add(30 * time.Millisecond),
		},
		{
			SpanID:       "span-llm",
			TraceID:      "trace-1",
			ParentSpanID: "span-node",
			RunID:        "run-trace",
			Kind:         "llm",
			Name:         "deepseek-flash",
			Status:       "ok",
			LatencyMs:    120,
			InputTokens:  500,
			OutputTokens: 80,
			CachedTokens: 200,
			CostUSD:      0.003,
			AttrsJSON:    `{"gen_ai.request.model":"deepseek-flash"}`,
			StartedAt:    base.Add(20 * time.Millisecond),
		},
		{
			SpanID:    "span-root",
			TraceID:   "trace-1",
			RunID:     "run-trace",
			Kind:      "run",
			Name:      "incident-run",
			Status:    "ok",
			LatencyMs: 200,
			StartedAt: base,
		},
		{
			SpanID:       "span-node",
			TraceID:      "trace-1",
			ParentSpanID: "span-root",
			RunID:        "run-trace",
			Kind:         "node",
			Name:         "diagnose",
			Status:       "ok",
			LatencyMs:    150,
			StartedAt:    base.Add(10 * time.Millisecond),
		},
		{
			SpanID:    "span-other",
			TraceID:   "trace-2",
			RunID:     "other-run",
			Kind:      "run",
			Name:      "other-run",
			Status:    "ok",
			StartedAt: base,
		},
	}
	for _, span := range spans {
		if err := spanRepo.Create(ctx, span); err != nil {
			t.Fatalf("create span %s: %v", span.SpanID, err)
		}
	}
	tree, err := spanRepo.ListByRun(ctx, "run-trace")
	if err != nil {
		t.Fatalf("list spans by run: %v", err)
	}
	if len(tree) != 4 {
		t.Fatalf("expected 4 spans for run-trace, got %d", len(tree))
	}
	expectedOrder := []string{"span-root", "span-node", "span-llm", "span-tool"}
	for i, want := range expectedOrder {
		if tree[i].SpanID != want {
			t.Fatalf("expected span %s at position %d, got %s", want, i, tree[i].SpanID)
		}
	}
	if tree[0].ParentSpanID != "" || tree[1].ParentSpanID != "span-root" || tree[2].ParentSpanID != "span-node" || tree[3].ParentSpanID != "span-node" {
		t.Fatalf("span tree parent links not preserved: %+v", tree)
	}
	if tree[2].InputTokens != 500 || tree[2].OutputTokens != 80 || tree[2].CachedTokens != 200 || tree[2].CostUSD != 0.003 {
		t.Fatalf("llm token/cost fields not persisted: %+v", tree[2])
	}
	if tree[3].LatencyMs != 42 || tree[3].AttrsJSON != `{"tool":"k8s_get_pods"}` {
		t.Fatalf("tool span fields not persisted: %+v", tree[3])
	}

	// Structured Incident Runbook fields round-trip.
	kbRepo := KnowledgeRepo{Store: store}
	now := time.Now().UTC()
	doc := &domain.KnowledgeDoc{
		ID:              "kb-runbook-1",
		Title:           "CrashLoopBackOff Runbook",
		Category:        "incident",
		Tags:            "crashloop,oom",
		Content:         "Check previous container logs and resource limits.",
		SymptomPatterns: "CrashLoopBackOff,OOMKilled,ExitCode 137",
		Scope:           "kind=Deployment,Pod",
		ExclusionRules:  "不要直接拉取超过 5MB 的二进制 core dump，先看 previous 容器最后 60 行日志",
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := kbRepo.Create(ctx, doc); err != nil {
		t.Fatalf("create runbook: %v", err)
	}
	docs, err := kbRepo.List(ctx)
	if err != nil {
		t.Fatalf("list knowledge docs: %v", err)
	}
	var found *domain.KnowledgeDoc
	for _, d := range docs {
		if d.ID == doc.ID {
			found = d
			break
		}
	}
	if found == nil {
		t.Fatalf("created runbook not found in list")
	}
	if found.SymptomPatterns != doc.SymptomPatterns {
		t.Fatalf("symptom_patterns mismatch: got %q", found.SymptomPatterns)
	}
	if found.Scope != doc.Scope {
		t.Fatalf("scope mismatch: got %q", found.Scope)
	}
	if found.ExclusionRules != doc.ExclusionRules {
		t.Fatalf("exclusion_rules mismatch: got %q", found.ExclusionRules)
	}
}
