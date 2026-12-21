// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package identity

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Plans cap what a user can create or use on a shared (hosted) server. Users without a plan, and admins,
// have no limits, and no plan exists until an admin creates one, so a self-hosted server is unaffected.
// A nil limit is unlimited; 0 allows none.

// Resource is something a plan limits.
type Resource string

const (
	ResourceNodes             Resource = "nodes"
	ResourceScheduledTasks    Resource = "scheduled_tasks"
	ResourceServiceMonitors   Resource = "service_monitors"
	ResourceFileShares        Resource = "file_shares"
	ResourceBackupStorage     Resource = "backup_storage"     // bytes of backup copies on this server's disk
	ResourceAIDiagnostics     Resource = "ai_diagnostics"     // per calendar month
	ResourceAssistantMessages Resource = "assistant_messages" // per calendar day
)

// Resources lists every limited resource, in display order.
var Resources = []Resource{
	ResourceNodes, ResourceScheduledTasks, ResourceServiceMonitors, ResourceFileShares,
	ResourceBackupStorage, ResourceAIDiagnostics, ResourceAssistantMessages,
}

// Plan features: functions a plan unlocks. The keys match the server's experimental features
// (EXPERIMENTAL_FEATURES), which must also be on.
const FeatureClusters = "clusters"

// PlanFeatures lists every feature a plan can include.
var PlanFeatures = []string{FeatureClusters}

// metered resources are counted from usage events (each use adds one) instead of what exists now.
func (r Resource) metered() bool {
	return r == ResourceAIDiagnostics || r == ResourceAssistantMessages
}

var (
	ErrLimitReached = errors.New("plan limit reached")
	ErrPlanNotFound = errors.New("plan not found")
	ErrPlanExists   = errors.New("a plan with this id already exists")
	ErrPlanInUse    = errors.New("plan is assigned to users")
	ErrInvalidPlan  = errors.New("invalid plan")
	// ErrFeatureNotInPlan is matched by *FeatureError.
	ErrFeatureNotInPlan = errors.New("feature not included in plan")
)

// FeatureError says which feature the user's plan does not include.
type FeatureError struct{ Feature string }

func (e *FeatureError) Error() string { return "your plan does not include " + e.Feature }

func (e *FeatureError) Is(target error) bool { return target == ErrFeatureNotInPlan }

// LimitError says which limit a request hit. It matches ErrLimitReached with errors.Is.
type LimitError struct {
	Resource Resource
	Limit    int64
}

func (e *LimitError) Error() string {
	switch e.Resource {
	case ResourceNodes:
		return fmt.Sprintf("node limit reached (%d)", e.Limit)
	case ResourceScheduledTasks:
		return fmt.Sprintf("scheduled task limit reached (%d)", e.Limit)
	case ResourceServiceMonitors:
		return fmt.Sprintf("service monitor limit reached (%d)", e.Limit)
	case ResourceFileShares:
		return fmt.Sprintf("file share limit reached (%d)", e.Limit)
	case ResourceBackupStorage:
		return fmt.Sprintf("backup storage limit reached (%s)", formatBytes(e.Limit))
	case ResourceAIDiagnostics:
		return fmt.Sprintf("monthly AI diagnostic limit reached (%d)", e.Limit)
	case ResourceAssistantMessages:
		return fmt.Sprintf("daily assistant message limit reached (%d)", e.Limit)
	}
	return fmt.Sprintf("%s limit reached (%d)", e.Resource, e.Limit)
}

func (e *LimitError) Is(target error) bool { return target == ErrLimitReached }

// PlanLimits are a plan's caps; nil is unlimited.
type PlanLimits struct {
	MaxNodes                *int64 `json:"max_nodes" db:"max_nodes"`
	MaxScheduledTasks       *int64 `json:"max_scheduled_tasks" db:"max_scheduled_tasks"`
	MaxServiceMonitors      *int64 `json:"max_service_monitors" db:"max_service_monitors"`
	MaxFileShares           *int64 `json:"max_file_shares" db:"max_file_shares"`
	MaxBackupStorageBytes   *int64 `json:"max_backup_storage_bytes" db:"max_backup_storage_bytes"`
	MaxAIDiagnosticsMonth   *int64 `json:"max_ai_diagnostics_month" db:"max_ai_diagnostics_month"`
	MaxAssistantMessagesDay *int64 `json:"max_assistant_messages_day" db:"max_assistant_messages_day"`
}

// For returns the limit of a resource.
func (l PlanLimits) For(r Resource) *int64 {
	switch r {
	case ResourceNodes:
		return l.MaxNodes
	case ResourceScheduledTasks:
		return l.MaxScheduledTasks
	case ResourceServiceMonitors:
		return l.MaxServiceMonitors
	case ResourceFileShares:
		return l.MaxFileShares
	case ResourceBackupStorage:
		return l.MaxBackupStorageBytes
	case ResourceAIDiagnostics:
		return l.MaxAIDiagnosticsMonth
	case ResourceAssistantMessages:
		return l.MaxAssistantMessagesDay
	}
	return nil
}

func (l PlanLimits) all() []*int64 {
	return []*int64{l.MaxNodes, l.MaxScheduledTasks, l.MaxServiceMonitors, l.MaxFileShares,
		l.MaxBackupStorageBytes, l.MaxAIDiagnosticsMonth, l.MaxAssistantMessagesDay}
}

// Plan is a named set of limits.
type Plan struct {
	ID          string `json:"id" db:"id"`
	Name        string `json:"name" db:"name"`
	Description string `json:"description" db:"description"`
	// IsDefault marks the plan new accounts get.
	IsDefault  bool `json:"is_default" db:"is_default"`
	PlanLimits `json:"limits"`
	// Features are the functions the plan unlocks (PlanFeatures).
	Features []string `json:"features" db:"-"`
	// UsersCount is how many users have the plan (listings only).
	UsersCount int       `json:"users_count" db:"users_count"`
	CreatedAt  time.Time `json:"created_at" db:"created_at"`
	UpdatedAt  time.Time `json:"updated_at" db:"updated_at"`
}

// PlanInput creates or replaces a plan.
type PlanInput struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	IsDefault   bool       `json:"is_default"`
	Limits      PlanLimits `json:"limits"`
	Features    []string   `json:"features"`
}

// Has reports whether the plan includes a feature.
func (p *Plan) Has(feature string) bool {
	for _, f := range p.Features {
		if f == feature {
			return true
		}
	}
	return false
}

// Usage captures current resource utilization for a user.
type Usage struct {
	NodesCount             int   `json:"nodes_count"`
	ProjectsCount          int   `json:"projects_count"`
	CustomCommandsCount    int   `json:"custom_commands_count"`
	BackupStorageBytes     int64 `json:"backup_storage_bytes"`
	AIDiagnosticsThisMonth int   `json:"ai_diagnostics_this_month"`

	// Plan is the user's plan; nil when they have none (no limits).
	Plan *PlanSummary `json:"plan"`
	// Unlimited is true when no limit applies (no plan, or an admin).
	Unlimited bool `json:"unlimited"`
	// Limits has what each limited resource uses now and its cap (nil = unlimited).
	Limits map[Resource]ResourceUsage `json:"limits"`
}

// PlanSummary names a user's plan.
type PlanSummary struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ResourceUsage is the use of one resource against its limit.
type ResourceUsage struct {
	Used  int64  `json:"used"`
	Limit *int64 `json:"limit"`
}

// UserPlan is what limits apply to a user.
type UserPlan struct {
	Role     string
	IsActive bool
	Plan     *Plan
}

// PlanRepository stores plans and counts what users use.
type PlanRepository interface {
	GetUserUsageCounts(userID string) (nodesCount, projectsCount, commandsCount int, backupStorageBytes int64, aiDiagnosticsThisMonth int, err error)
	// GetUserPlan returns the user's role and plan; nil, nil for an unknown user.
	GetUserPlan(userID string) (*UserPlan, error)
	// CountResource counts what the user has (or used this period, for metered resources) of a resource
	// stored in the database.
	CountResource(userID string, r Resource) (int64, error)
	RecordUsage(userID string, r Resource) error

	ListPlans() ([]*Plan, error)
	GetPlan(id string) (*Plan, error)
	// CreatePlan returns ErrPlanExists for a taken id. Marking it default clears the previous default.
	CreatePlan(in PlanInput) (*Plan, error)
	UpdatePlan(id string, in PlanInput) (*Plan, error)
	// DeletePlan returns ErrPlanInUse while users have it.
	DeletePlan(id string) error
	// SetUserPlan assigns a plan (nil removes it); ErrUserNotFound / ErrPlanNotFound.
	SetUserPlan(userID string, planID *string) error
}

// UsageCounter counts a resource that does not live in the database (e.g. bytes on disk).
type UsageCounter func(userID string) (int64, error)

// PlanService checks limits and manages plans.
type PlanService struct {
	repo PlanRepository

	countersMu sync.RWMutex
	counters   map[Resource]UsageCounter

	// locks serializes the check and the creation of one user's resources, so concurrent requests cannot
	// both pass the last free slot. Per process only.
	locksMu sync.Mutex
	locks   map[string]*userLock
}

type userLock struct {
	mu   sync.Mutex
	refs int
}

func NewPlanService(repo PlanRepository) *PlanService {
	return &PlanService{repo: repo, counters: map[Resource]UsageCounter{}, locks: map[string]*userLock{}}
}

// RegisterCounter sets how a resource kept outside the database is counted.
func (s *PlanService) RegisterCounter(r Resource, c UsageCounter) {
	s.countersMu.Lock()
	defer s.countersMu.Unlock()
	s.counters[r] = c
}

func (s *PlanService) lockUser(userID string) func() {
	s.locksMu.Lock()
	l := s.locks[userID]
	if l == nil {
		l = &userLock{}
		s.locks[userID] = l
	}
	l.refs++
	s.locksMu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		s.locksMu.Lock()
		if l.refs--; l.refs == 0 {
			delete(s.locks, userID)
		}
		s.locksMu.Unlock()
	}
}

// limitsFor returns the limits that apply to a user; nil when none do.
func (s *PlanService) limitsFor(userID string) (*Plan, error) {
	up, err := s.repo.GetUserPlan(userID)
	if err != nil || up == nil {
		return nil, err
	}
	if up.Role == RoleAdmin && up.IsActive {
		return nil, nil
	}
	return up.Plan, nil
}

func (s *PlanService) count(userID string, r Resource) (int64, error) {
	s.countersMu.RLock()
	c := s.counters[r]
	s.countersMu.RUnlock()
	if c != nil {
		return c(userID)
	}
	return s.repo.CountResource(userID, r)
}

// Acquire checks that the user can add `add` of a resource (1 for a new item, bytes for storage) and holds
// the user's lock until release is called, so the caller creates the resource before anyone else checks.
// It returns a *LimitError (errors.Is ErrLimitReached) when the plan does not allow it. Always call release.
func (s *PlanService) Acquire(userID string, r Resource, add int64) (release func(), err error) {
	if s == nil || userID == "" {
		return func() {}, nil
	}
	release = s.lockUser(userID)
	if err := s.check(userID, r, add); err != nil {
		release()
		return func() {}, err
	}
	return release, nil
}

// Check reports whether the user could add `add` of a resource now, without holding anything.
func (s *PlanService) Check(userID string, r Resource, add int64) error {
	if s == nil || userID == "" {
		return nil
	}
	return s.check(userID, r, add)
}

func (s *PlanService) check(userID string, r Resource, add int64) error {
	plan, err := s.limitsFor(userID)
	if err != nil {
		return err
	}
	if plan == nil {
		return nil
	}
	limit := plan.For(r)
	if limit == nil {
		return nil
	}
	used, err := s.count(userID, r)
	if err != nil {
		return err
	}
	if add < 1 {
		add = 1
	}
	if used+add > *limit {
		return &LimitError{Resource: r, Limit: *limit}
	}
	return nil
}

// Remaining is how much more of a resource the user may add: nil when unlimited. It errors with a
// *LimitError when nothing is left.
func (s *PlanService) Remaining(userID string, r Resource) (*int64, error) {
	if s == nil || userID == "" {
		return nil, nil
	}
	plan, err := s.limitsFor(userID)
	if err != nil || plan == nil || plan.For(r) == nil {
		return nil, err
	}
	limit := *plan.For(r)
	used, err := s.count(userID, r)
	if err != nil {
		return nil, err
	}
	left := limit - used
	if left <= 0 {
		return nil, &LimitError{Resource: r, Limit: limit}
	}
	return &left, nil
}

// HasFeature reports whether the user's plan includes a feature. Users without a plan, and admins, have
// every feature (the server's own switch still applies).
func (s *PlanService) HasFeature(userID, feature string) (bool, error) {
	if s == nil || userID == "" {
		return true, nil
	}
	plan, err := s.limitsFor(userID)
	if err != nil {
		return false, err
	}
	return plan == nil || plan.Has(feature), nil
}

// Use records one use of a metered resource (an AI diagnostic, an assistant message) if the plan allows it.
func (s *PlanService) Use(userID string, r Resource) error {
	if s == nil || userID == "" {
		return nil
	}
	release, err := s.Acquire(userID, r, 1)
	defer release()
	if err != nil {
		return err
	}
	return s.repo.RecordUsage(userID, r)
}

// RecordUse records one use of a metered resource without checking the limit; for callers that checked it
// with Acquire and still hold the lock.
func (s *PlanService) RecordUse(userID string, r Resource) error {
	if s == nil || userID == "" {
		return nil
	}
	return s.repo.RecordUsage(userID, r)
}

// GetUsage calculates current resource utilization figures for a user and their limits.
func (s *PlanService) GetUsage(userID string) (*Usage, error) {
	nodes, projects, commands, backupBytes, aiDiagCount, err := s.repo.GetUserUsageCounts(userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get usage counts: %w", err)
	}
	u := &Usage{
		NodesCount:             nodes,
		ProjectsCount:          projects,
		CustomCommandsCount:    commands,
		BackupStorageBytes:     backupBytes,
		AIDiagnosticsThisMonth: aiDiagCount,
		Limits:                 map[Resource]ResourceUsage{},
	}
	up, err := s.repo.GetUserPlan(userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get user plan: %w", err)
	}
	var plan *Plan
	if up != nil && up.Plan != nil {
		plan = up.Plan
		u.Plan = &PlanSummary{ID: plan.ID, Name: plan.Name}
	}
	admin := up != nil && up.Role == RoleAdmin && up.IsActive
	u.Unlimited = plan == nil || admin
	for _, r := range Resources {
		used, err := s.count(userID, r)
		if err != nil {
			return nil, fmt.Errorf("failed to count %s: %w", r, err)
		}
		ru := ResourceUsage{Used: used}
		if !u.Unlimited {
			ru.Limit = plan.For(r)
		}
		u.Limits[r] = ru
	}
	return u, nil
}

// ─── Plan administration (admin only; the handler checks the role) ──────────

var planIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

func validatePlan(in *PlanInput, creating bool) error {
	in.ID = strings.ToLower(strings.TrimSpace(in.ID))
	in.Name = strings.TrimSpace(in.Name)
	in.Description = strings.TrimSpace(in.Description)
	if creating && !planIDPattern.MatchString(in.ID) {
		return fmt.Errorf("%w: id must be 1 to 32 lowercase letters, digits or dashes", ErrInvalidPlan)
	}
	if in.Name == "" || len(in.Name) > 100 {
		return fmt.Errorf("%w: name is required (at most 100 characters)", ErrInvalidPlan)
	}
	if len(in.Description) > 500 {
		return fmt.Errorf("%w: description must be at most 500 characters", ErrInvalidPlan)
	}
	for _, v := range in.Limits.all() {
		if v != nil && *v < 0 {
			return fmt.Errorf("%w: limits must be 0 or more (null for unlimited)", ErrInvalidPlan)
		}
	}
	features := []string{}
	for _, f := range in.Features {
		f = strings.ToLower(strings.TrimSpace(f))
		known := false
		for _, k := range PlanFeatures {
			known = known || k == f
		}
		if !known {
			return fmt.Errorf("%w: unknown feature %q (known: %s)", ErrInvalidPlan, f, strings.Join(PlanFeatures, ", "))
		}
		dup := false
		for _, g := range features {
			dup = dup || g == f
		}
		if !dup {
			features = append(features, f)
		}
	}
	in.Features = features
	return nil
}

func (s *PlanService) ListPlans() ([]*Plan, error) { return s.repo.ListPlans() }

func (s *PlanService) GetPlan(id string) (*Plan, error) { return s.repo.GetPlan(id) }

// GetUserPlan returns a user's role and plan; nil, nil for an unknown user.
func (s *PlanService) GetUserPlan(userID string) (*UserPlan, error) {
	return s.repo.GetUserPlan(userID)
}

func (s *PlanService) CreatePlan(in PlanInput) (*Plan, error) {
	if err := validatePlan(&in, true); err != nil {
		return nil, err
	}
	return s.repo.CreatePlan(in)
}

func (s *PlanService) UpdatePlan(id string, in PlanInput) (*Plan, error) {
	if err := validatePlan(&in, false); err != nil {
		return nil, err
	}
	return s.repo.UpdatePlan(id, in)
}

func (s *PlanService) DeletePlan(id string) error { return s.repo.DeletePlan(id) }

// SetUserPlan assigns a plan to a user; an empty planID removes it.
func (s *PlanService) SetUserPlan(userID, planID string) error {
	planID = strings.TrimSpace(planID)
	if planID == "" {
		return s.repo.SetUserPlan(userID, nil)
	}
	return s.repo.SetUserPlan(userID, &planID)
}

func formatBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}
