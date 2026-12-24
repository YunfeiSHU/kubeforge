package persistence

import (
	"context"
	"github.com/google/uuid"
	"github.com/kubeforge/k8s-dev-agent/internal/config"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestApprovalBinding(t *testing.T) {
	s, db := openTestStore(t)
	if dsn := os.Getenv("KF_TEST_PG_DSN"); dsn != "" {
		var err error
		db, err = OpenDB(config.DatabaseConfig{Driver: "postgres", DSN: dsn})
		if err != nil {
			t.Fatal(err)
		}
		s = NewStore(db)
	}
	ctx := context.Background()
	a := &domain.ApprovalRequest{ID: uuid.NewString(), Status: domain.ApprovalPending, ManifestYAML: "approved", UpdatedAt: time.Now()}
	if err := s.CreateApproval(ctx, a); err != nil {
		t.Fatal(err)
	}
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, e := s.TransitionApprovalStatusCAS(ctx, a.ID, 1, domain.ApprovalPending, domain.ApprovalExecuting, domain.ApprovalTransitionPatch{}); e == nil {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("wins %d", wins.Load())
	}
	if err := s.QuarantineStale(ctx, time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	b, e := s.GetApprovalByID(ctx, a.ID)
	if e != nil || b.Status != "needs_review" {
		t.Fatalf("recovery %v %v", b, e)
	}
	if e = db.Model(&ApprovalModel{}).Where("id=?", a.ID).Update("manifest_yaml", "changed").Error; e != nil {
		t.Fatal(e)
	}
	if _, e = s.GetApprovalByID(ctx, a.ID); e != domain.ErrConflict {
		t.Fatal("changed payload accepted")
	}
}
