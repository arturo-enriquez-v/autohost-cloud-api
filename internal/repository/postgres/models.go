// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package postgres

import (
	"database/sql"
	"time"
)

// NodeCommandModel represents the node_commands table row.
type NodeCommandModel struct {
	ID          string         `db:"id"`
	NodeID      string         `db:"node_id"`
	Name        string         `db:"name"`
	Description sql.NullString `db:"description"`
	Type        string         `db:"type"`
	ScriptPath  sql.NullString `db:"script_path"`
	CreatedAt   time.Time      `db:"created_at"`
}

// JobModel represents the jobs table row.
type JobModel struct {
	ID          string         `db:"id"`
	NodeID      string         `db:"node_id"`
	CommandName string         `db:"command_name"`
	CommandType string         `db:"command_type"`
	Status      string         `db:"status"`
	Params      string         `db:"params"`
	Output      sql.NullString `db:"output"`
	Error       sql.NullString `db:"error"`
	CreatedAt   time.Time      `db:"created_at"`
	StartedAt   *time.Time     `db:"started_at"`
	FinishedAt  *time.Time     `db:"finished_at"`
	// Only selected by the pending-jobs query.
	DispatchedAt *time.Time `db:"dispatched_at"`
}

// UserModel representa la estructura de la tabla users
type UserModel struct {
	ID              string    `db:"id"`
	Email           string    `db:"email"`
	Name            *string   `db:"name"`
	AvatarURL       *string   `db:"avatar_url"`
	Role            string    `db:"role"`
	IsActive        bool      `db:"is_active"`
	CreatedBy       *string   `db:"created_by"`
	PasswordHash    *string   `db:"password_hash"`
	OAuthProvider   *string   `db:"oauth_provider"`
	OAuthProviderID *string   `db:"oauth_provider_id"`
	CreatedAt       time.Time `db:"created_at"`
	UpdatedAt       time.Time `db:"updated_at"`
}

// NodeModel representa la estructura de la tabla nodes
type NodeModel struct {
	ID           string     `db:"id"`
	Hostname     string     `db:"hostname"`
	IPLocal      string     `db:"ip_local"`
	IPVPN        *string    `db:"ip_vpn"`
	OS           string     `db:"os"`
	Arch         string     `db:"arch"`
	VersionAgent string     `db:"version_agent"`
	OwnerID      *string    `db:"owner_id"`
	ProjectID    *string    `db:"project_id"`
	IsLocal      bool       `db:"is_local"`
	LastSeenAt   *time.Time `db:"last_seen_at"`
	CreatedAt    time.Time  `db:"created_at"`
	UpdatedAt    time.Time  `db:"updated_at"`
	IsVM         bool       `db:"is_vm"`
	VMID         *string    `db:"vm_id"`
	HostNodeID   *string    `db:"host_node_id"`
	HostHostname *string    `db:"host_hostname"`
}

// EnrollTokenModel representa la estructura de la tabla enroll_tokens
type EnrollTokenModel struct {
	ID        string     `db:"id"`
	Token     string     `db:"token"`
	UserID    string     `db:"user_id"`
	ExpiresAt time.Time  `db:"expires_at"`
	UsedAt    *time.Time `db:"used_at"`
	CreatedAt time.Time  `db:"created_at"`
}
