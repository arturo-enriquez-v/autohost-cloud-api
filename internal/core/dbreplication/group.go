// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

// Package dbreplication keeps streaming replicas of PostgreSQL containers on other nodes: a group is a
// primary container and its replica. The service sets a group up with agent jobs (db.*) and follows it.
// Design: docs/design/replicas-bases-de-datos.md.
package dbreplication

import (
	"errors"
	"time"
)

type Mode string

const (
	ModeAsync Mode = "async"
	ModeSync  Mode = "sync"
)

type Status string

const (
	StatusProvisioning Status = "provisioning"
	StatusStreaming    Status = "streaming"
	StatusLagging      Status = "lagging"
	StatusBroken       Status = "broken"
	StatusPromoted     Status = "promoted"
	StatusFailed       Status = "failed"
	StatusRemoving     Status = "removing"
	// StatusSwitching is a group whose primary and replica are swapping roles.
	StatusSwitching Status = "switching"
)

// Steps of a group being set up.
const (
	StepNone      = ""
	StepChecking  = "checking"
	StepPreparing = "preparing"
	StepCopying   = "copying"
)

// Steps of a group switching roles: checking the replica can be a primary, stopping the primary,
// promoting the replica, preparing it as the primary (StepPreparing) and starting the old primary as its
// replica.
const (
	StepStopping  = "stopping"
	StepPromoting = "promoting"
	StepFollowing = "following"
)

// runningStatuses are those of a set-up group whose replica follows the primary.
var runningStatuses = []Status{StatusStreaming, StatusLagging, StatusBroken}

var (
	ErrGroupNotFound         = errors.New("replication group not found")
	ErrPrimaryInUse          = errors.New("this container already has a replica")
	ErrSameNode              = errors.New("the replica must be on another node")
	ErrNodeOffline           = errors.New("both nodes must be online")
	ErrNodeWithoutVPN        = errors.New("both nodes need a VPN address")
	ErrInvalidMode           = errors.New("mode must be async or sync")
	ErrInvalidWalKeepLimit   = errors.New("wal_keep_limit_mb must be between 64 and 1048576")
	ErrInvalidContainer      = errors.New("invalid container name")
	ErrNotPromotable         = errors.New("only a replica that is set up can be promoted")
	ErrNotSync               = errors.New("the group is not synchronous")
	ErrBusy                  = errors.New("the group is busy: wait until the current step ends")
	ErrNotSwitchable         = errors.New("the roles can only be switched while the replica is streaming")
	ErrSwitched              = errors.New("the roles are switched: switch them back before deleting the group, or promote the replica")
	ErrEncryptionUnavailable = errors.New("the server cannot store the replication password: set SECRETS_ENCRYPTION_KEY")
)

// Group is a primary PostgreSQL container and its replica on another node.
type Group struct {
	ID               string `db:"id"                json:"id"`
	UserID           string `db:"user_id"           json:"user_id"`
	Engine           string `db:"engine"            json:"engine"`
	Mode             Mode   `db:"mode"              json:"mode"`
	Status           Status `db:"status"            json:"status"`
	Step             string `db:"step"              json:"step"`
	PrimaryNodeID    string `db:"primary_node_id"   json:"primary_node_id"`
	PrimaryContainer string `db:"primary_container" json:"primary_container"`
	ReplicaNodeID    string `db:"replica_node_id"   json:"replica_node_id"`
	ReplicaContainer string `db:"replica_container" json:"replica_container"`
	PublishReplica   bool   `db:"publish_replica"   json:"publish_replica"`
	WalKeepLimitMB   int    `db:"wal_keep_limit_mb" json:"wal_keep_limit_mb"`
	// Switched says the roles were switched an odd number of times: the primary is the copy the group
	// created and the replica the user's original container.
	Switched bool `db:"switched" json:"switched"`

	PasswordSealed *string `db:"password_sealed" json:"-"`
	InspectResult  *string `db:"inspect_result"  json:"-"`
	CheckResult    *string `db:"check_result"    json:"-"`

	Image      *string  `db:"image"      json:"image,omitempty"`
	PGVersion  *string  `db:"pg_version" json:"pg_version,omitempty"`
	PGData     *string  `db:"pgdata"     json:"-"`
	DataMount  *string  `db:"data_mount" json:"-"`
	AdminUser  *string  `db:"admin_user" json:"-"`
	ServerArgs []string `db:"-"          json:"-"`

	// PrimaryHost and PrimaryPort are where the replica connects (the primary node's VPN address); Relay
	// names the container forwarding it when the primary does not publish its port.
	PrimaryHost *string `db:"primary_host" json:"primary_host,omitempty"`
	PrimaryPort *string `db:"primary_port" json:"primary_port,omitempty"`
	Relay       *string `db:"relay"        json:"relay,omitempty"`
	// ReplicaPort is where the replica is published (read-only, VPN address only) when asked.
	ReplicaPort *string `db:"replica_port" json:"replica_port,omitempty"`

	PrimaryStatus *string    `db:"primary_status"  json:"-"`
	ReplicaStatus *string    `db:"replica_status"  json:"-"`
	LagSeconds    *float64   `db:"lag_seconds"     json:"lag_seconds,omitempty"`
	RetainedBytes *int64     `db:"retained_bytes"  json:"retained_bytes,omitempty"`
	FailedChecks  int        `db:"failed_checks"   json:"-"`
	LastCheckedAt *time.Time `db:"last_checked_at" json:"last_checked_at,omitempty"`
	RemovalDone   int        `db:"removal_done"    json:"-"`

	// Endpoints are the group's access points; Get and List fill them.
	Endpoints []*Endpoint `db:"-" json:"endpoints,omitempty"`
	// Warnings are what the replica does not carry or keep the same.
	Warnings []string `db:"-" json:"warnings"`
	// Error says what failed; FailedJobID is the job whose error has the node's reason.
	Error       *string   `db:"error"         json:"error,omitempty"`
	FailedJobID *string   `db:"failed_job_id" json:"failed_job_id,omitempty"`
	CreatedAt   time.Time `db:"created_at"    json:"created_at"`
	UpdatedAt   time.Time `db:"updated_at"    json:"updated_at"`
}

// Update changes a group. Nil fields keep their value; Warnings are added.
type Update struct {
	Mode          *Mode
	Status        *Status
	Step          *string
	Password      *string
	Image         *string
	PGVersion     *string
	PGData        *string
	DataMount     *string
	AdminUser     *string
	ServerArgs    []string
	PrimaryHost   *string
	PrimaryPort   *string
	Relay         *string
	ReplicaPort   *string
	LagSeconds    *float64
	RetainedBytes *int64
	FailedChecks  *int
	CheckedAt     *time.Time
	RemovalDone   *int
	Warnings      []string
	Error         *string
	FailedJobID   *string
	ClearError    bool
	// SwapRoles swaps the primary and replica nodes and containers and flips Switched.
	SwapRoles bool
}

// Job kinds: which step a job result belongs to.
const (
	jobInspect        = "inspect"
	jobCheck          = "check"
	jobPrepare        = "prepare"
	jobCreate         = "create"
	jobStatusPrimary  = "status_primary"
	jobStatusReplica  = "status_replica"
	jobPromote        = "promote"
	jobAsync          = "async"
	jobAutoAsync      = "auto_async"
	jobRemovePrimary  = "remove_primary"
	jobRemoveReplica  = "remove_replica"
	jobCleanupPrimary = "cleanup_primary"

	jobSwitchCheck   = "switch_check"
	jobSwitchStop    = "switch_stop"
	jobSwitchPromote = "switch_promote"
	jobSwitchPrepare = "switch_prepare"
	jobSwitchFollow  = "switch_follow"
	jobSwitchRestart = "switch_restart"

	jobEndpointApply  = "endpoint_apply"
	jobEndpointRemove = "endpoint_remove"
)

// Repository stores groups. Every query a user triggers filters by the owner.
type Repository interface {
	Create(g *Group) (*Group, error)
	GetByID(id string) (*Group, error)
	ListByUser(userID string) ([]*Group, error)
	// ListRunning returns the set-up groups whose replica follows the primary.
	ListRunning() ([]*Group, error)
	// ListStale returns groups provisioning, switching or removing without news since before.
	ListStale(before time.Time) ([]*Group, error)
	// Transition applies u if the group's status is one of from (and, when steps is not empty, its step one
	// of steps). It reports whether it applied.
	Transition(id string, from []Status, steps []string, u Update) (bool, error)
	// SaveCheck stores db.inspect's or db.replica.check's result and returns both, as stored.
	SaveCheck(id, kind, result string) (inspect, check *string, err error)
	// SaveStatus stores a side's db.replication.status result and returns both, as stored.
	SaveStatus(id, kind, result string) (primary, replica *string, err error)
	// CountRemoval adds a finished removal step and returns how many are done.
	CountRemoval(id string) (int, error)
	Delete(id string) error
	// AddJob records a job of a group (and of one of its access points, when endpointID is not empty).
	AddJob(jobID, groupID, endpointID, kind string) error
	// FindJob returns what a job belongs to, or ErrGroupNotFound.
	FindJob(jobID string) (JobRef, error)
	EndpointRepository
}
