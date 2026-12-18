// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package dbreplication

import (
	"errors"
	"time"
)

// An access point is a proxy on a node that forwards to the group's current primary, so apps keep one
// address when the primary changes. Design: docs/design/proxy-bases-de-datos.md.

type EndpointStatus string

const (
	EndpointApplying EndpointStatus = "applying"
	EndpointReady    EndpointStatus = "ready"
	EndpointFailed   EndpointStatus = "failed"
)

var (
	ErrEndpointNotFound   = errors.New("access point not found")
	ErrEndpointExists     = errors.New("this cluster already has an access point on that node")
	ErrInvalidNetworks    = errors.New("networks must be the node's user-defined Docker networks, at most 16")
	ErrInvalidPublishPort = errors.New("publish_port must be a port number")
	ErrEndpointNoListener = errors.New("an access point needs a network or a published port")
	ErrGroupClosed        = errors.New("access points can only be added to a cluster that is set up or being set up")
)

// Endpoint is an access point of a group on a node. Status, Target and Paused are what the node last
// applied.
type Endpoint struct {
	ID          string         `db:"id"           json:"id"`
	GroupID     string         `db:"group_id"     json:"group_id"`
	NodeID      string         `db:"node_id"      json:"node_id"`
	Alias       string         `db:"alias"        json:"alias"`
	Networks    []string       `db:"-"            json:"networks"`
	PublishPort *string        `db:"publish_port" json:"publish_port,omitempty"`
	Status      EndpointStatus `db:"status"       json:"status"`
	// Target is the address the proxy forwards to, "host:port".
	Target      *string   `db:"target"        json:"target,omitempty"`
	Paused      bool      `db:"paused"        json:"paused"`
	LastJobID   *string   `db:"last_job_id"   json:"-"`
	Error       *string   `db:"error"         json:"error,omitempty"`
	FailedJobID *string   `db:"failed_job_id" json:"failed_job_id,omitempty"`
	CreatedAt   time.Time `db:"created_at"    json:"created_at"`
	UpdatedAt   time.Time `db:"updated_at"    json:"updated_at"`
}

// EndpointRequest creates or changes an access point. Alias is only used when creating; empty picks
// "<original container>-proxy".
type EndpointRequest struct {
	NodeID      string
	Alias       string
	Networks    []string
	PublishPort string
}

// EndpointRepository stores access points.
type EndpointRepository interface {
	// CreateEndpoint returns ErrEndpointExists when the group has one on that node already.
	CreateEndpoint(e *Endpoint) (*Endpoint, error)
	GetEndpoint(id string) (*Endpoint, error)
	ListEndpoints(groupID string) ([]*Endpoint, error)
	UpdateEndpointSpec(id string, networks []string, publishPort *string) error
	// EndpointApplying records the apply job whose result counts.
	EndpointApplying(id, jobID string) error
	// EndpointApplied and EndpointFailed apply only for the job EndpointApplying recorded last, so a late
	// result of an older apply changes nothing. They report whether they applied.
	EndpointApplied(id, jobID string, target *string, paused bool) (bool, error)
	EndpointFailed(id, jobID, msg string) (bool, error)
	DeleteEndpoint(id string) error
}

// JobRef is what a job belongs to.
type JobRef struct {
	GroupID string
	Kind    string
	// EndpointID is set for db.proxy.* jobs.
	EndpointID string
}
