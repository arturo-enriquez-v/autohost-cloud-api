// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package identity

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakePlanRepo struct {
	mu      sync.Mutex
	users   map[string]*UserPlan
	counts  map[Resource]int64
	used    []Resource
	created PlanInput
}

func (f *fakePlanRepo) GetUserUsageCounts(string) (int, int, int, int64, int, error) {
	return 0, 0, 0, 0, 0, nil
}
func (f *fakePlanRepo) GetUserPlan(id string) (*UserPlan, error) { return f.users[id], nil }
func (f *fakePlanRepo) CountResource(_ string, r Resource) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[r], nil
}
func (f *fakePlanRepo) RecordUsage(_ string, r Resource) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counts[r]++
	f.used = append(f.used, r)
	return nil
}
func (f *fakePlanRepo) ListPlans() ([]*Plan, error)   { return nil, nil }
func (f *fakePlanRepo) GetPlan(string) (*Plan, error) { return nil, ErrPlanNotFound }
func (f *fakePlanRepo) CreatePlan(in PlanInput) (*Plan, error) {
	f.created = in
	return &Plan{ID: in.ID, Features: in.Features}, nil
}
func (f *fakePlanRepo) UpdatePlan(string, PlanInput) (*Plan, error) { return nil, nil }
func (f *fakePlanRepo) DeletePlan(string) error                     { return nil }
func (f *fakePlanRepo) SetUserPlan(string, *string) error           { return nil }

func limit(n int64) *int64 { return &n }

func newPlanHarness() (*PlanService, *fakePlanRepo) {
	free := &Plan{ID: "free", Name: "Free", PlanLimits: PlanLimits{
		MaxNodes: limit(2), MaxScheduledTasks: limit(0), MaxAssistantMessagesDay: limit(3),
		MaxBackupStorageBytes: limit(1000),
	}}
	repo := &fakePlanRepo{counts: map[Resource]int64{}, users: map[string]*UserPlan{
		"ana":   {Role: "member", IsActive: true, Plan: free},
		"admin": {Role: RoleAdmin, IsActive: true, Plan: free},
		"bob":   {Role: "member", IsActive: true}, // no plan
	}}
	return NewPlanService(repo), repo
}

func TestPlanLimits_CountedResources(t *testing.T) {
	svc, repo := newPlanHarness()

	repo.counts[ResourceNodes] = 1
	if err := svc.Check("ana", ResourceNodes, 1); err != nil {
		t.Fatalf("second node refused: %v", err)
	}
	repo.counts[ResourceNodes] = 2
	err := svc.Check("ana", ResourceNodes, 1)
	var le *LimitError
	if !errors.Is(err, ErrLimitReached) || !errors.As(err, &le) || le.Limit != 2 || err.Error() != "node limit reached (2)" {
		t.Fatalf("third node: %v", err)
	}
	// 0 allows none; nil is unlimited.
	if err := svc.Check("ana", ResourceScheduledTasks, 1); !errors.Is(err, ErrLimitReached) {
		t.Fatalf("limit 0: %v", err)
	}
	if err := svc.Check("ana", ResourceServiceMonitors, 1); err != nil {
		t.Fatalf("unlimited resource: %v", err)
	}
	// Admins and users without a plan have no limits; neither do unknown users (nothing to own).
	for _, u := range []string{"admin", "bob", "nobody"} {
		if err := svc.Check(u, ResourceNodes, 1); err != nil {
			t.Fatalf("%s limited: %v", u, err)
		}
	}
	// A deactivated admin is not exempt.
	repo.users["admin"].IsActive = false
	if err := svc.Check("admin", ResourceNodes, 1); !errors.Is(err, ErrLimitReached) {
		t.Fatalf("deactivated admin exempt: %v", err)
	}
}

func TestPlanLimits_Storage(t *testing.T) {
	svc, _ := newPlanHarness()
	var used int64 = 900
	svc.RegisterCounter(ResourceBackupStorage, func(string) (int64, error) { return used, nil })

	if err := svc.Check("ana", ResourceBackupStorage, 100); err != nil {
		t.Fatalf("archive that fits: %v", err)
	}
	if err := svc.Check("ana", ResourceBackupStorage, 101); !errors.Is(err, ErrLimitReached) {
		t.Fatalf("archive that does not fit: %v", err)
	}
	if left, err := svc.Remaining("ana", ResourceBackupStorage); err != nil || left == nil || *left != 100 {
		t.Fatalf("Remaining = %v, %v", left, err)
	}
	used = 1000
	if _, err := svc.Remaining("ana", ResourceBackupStorage); !errors.Is(err, ErrLimitReached) {
		t.Fatalf("full storage: %v", err)
	}
	if left, err := svc.Remaining("bob", ResourceBackupStorage); err != nil || left != nil {
		t.Fatalf("no plan: %v, %v", left, err)
	}
}

func TestPlanLimits_MeteredUse(t *testing.T) {
	svc, repo := newPlanHarness()
	for i := 0; i < 3; i++ {
		if err := svc.Use("ana", ResourceAssistantMessages); err != nil {
			t.Fatalf("message %d: %v", i+1, err)
		}
	}
	if err := svc.Use("ana", ResourceAssistantMessages); !errors.Is(err, ErrLimitReached) {
		t.Fatalf("fourth message: %v", err)
	}
	if len(repo.used) != 3 {
		t.Fatalf("recorded %d uses, want 3 (a refused use is not recorded)", len(repo.used))
	}
}

// Concurrent creations cannot both take the last free slot: the check and the creation run under the
// user's lock.
func TestPlanLimits_AcquireSerializesTheLastSlot(t *testing.T) {
	svc, repo := newPlanHarness()
	repo.counts[ResourceNodes] = 1

	var created atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := svc.Acquire("ana", ResourceNodes, 1)
			defer release()
			if err != nil {
				return
			}
			time.Sleep(time.Millisecond) // the creation
			repo.mu.Lock()
			repo.counts[ResourceNodes]++
			repo.mu.Unlock()
			created.Add(1)
		}()
	}
	wg.Wait()
	if created.Load() != 1 || repo.counts[ResourceNodes] != 2 {
		t.Fatalf("created %d nodes past one free slot (now %d)", created.Load(), repo.counts[ResourceNodes])
	}
	if len(svc.locks) != 0 {
		t.Fatalf("%d user locks left behind", len(svc.locks))
	}
}

func TestPlanLimits_Usage(t *testing.T) {
	svc, repo := newPlanHarness()
	repo.counts[ResourceNodes] = 2
	u, err := svc.GetUsage("ana")
	if err != nil {
		t.Fatal(err)
	}
	if u.Unlimited || u.Plan == nil || u.Plan.ID != "free" {
		t.Fatalf("plan: %+v", u)
	}
	if n := u.Limits[ResourceNodes]; n.Used != 2 || n.Limit == nil || *n.Limit != 2 {
		t.Fatalf("nodes: %+v", n)
	}
	if m := u.Limits[ResourceServiceMonitors]; m.Limit != nil {
		t.Fatalf("unlimited resource has a limit: %+v", m)
	}
	admin, _ := svc.GetUsage("admin")
	if !admin.Unlimited || admin.Limits[ResourceNodes].Limit != nil {
		t.Fatalf("admin usage shows limits: %+v", admin)
	}
}

func TestPlanValidation(t *testing.T) {
	svc, _ := newPlanHarness()
	bad := []PlanInput{
		{ID: "", Name: "x"},
		{ID: "Has Space", Name: "x"},
		{ID: "ok", Name: ""},
		{ID: "ok", Name: "x", Limits: PlanLimits{MaxNodes: limit(-1)}},
	}
	for _, in := range bad {
		if _, err := svc.CreatePlan(in); !errors.Is(err, ErrInvalidPlan) {
			t.Errorf("CreatePlan(%+v) = %v, want ErrInvalidPlan", in, err)
		}
	}
	if p, err := svc.CreatePlan(PlanInput{ID: " Free ", Name: "Free"}); err != nil || p.ID != "free" {
		t.Fatalf("valid plan: %v, %v", p, err)
	}
}

func TestPlanFeatures(t *testing.T) {
	svc, repo := newPlanHarness()
	repo.users["ana"].Plan.Features = nil
	repo.users["admin"].Plan.Features = nil

	for user, want := range map[string]bool{"ana": false, "admin": true, "bob": true} {
		if has, err := svc.HasFeature(user, FeatureClusters); err != nil || has != want {
			t.Errorf("%s has clusters = %v, %v; want %v", user, has, err, want)
		}
	}
	repo.users["ana"].Plan.Features = []string{FeatureClusters}
	if has, _ := svc.HasFeature("ana", FeatureClusters); !has {
		t.Error("plan with clusters does not unlock them")
	}

	if _, err := svc.CreatePlan(PlanInput{ID: "x", Name: "X", Features: []string{"teleport"}}); !errors.Is(err, ErrInvalidPlan) {
		t.Fatalf("unknown feature: %v", err)
	}
	p, err := svc.CreatePlan(PlanInput{ID: "pro", Name: "Pro", Features: []string{" Clusters ", "clusters"}})
	if err != nil || p == nil {
		t.Fatalf("pro plan: %v", err)
	}
	if got := repo.created.Features; len(got) != 1 || got[0] != FeatureClusters {
		t.Fatalf("features not normalized: %q", got)
	}
}
