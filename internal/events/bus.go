// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

// Package events carries small change notifications about nodes (an agent connected, a job finished) from
// where they happen, usually the gRPC server, to the users' event streams (GET /v1/events), so the panel
// reloads what changed instead of polling.
package events

import (
	"context"
	"encoding/json"
	"log"
	"sync"

	"github.com/redis/go-redis/v9"
)

// Event types.
const (
	// TypeNodeStatus: a node's agent connected or disconnected. Data: status ("online" | "offline").
	TypeNodeStatus = "node.status"
	// TypeJobUpdated: a job got a result. Data: job_id, status, command_type. No output or errors: the
	// stream only says what to reload.
	TypeJobUpdated = "job.updated"
	// TypeMonitorUpdated: a service monitor got a check result (data: monitor_id, status,
	// consecutive_failures, latency_ms, message, checked_at). Sent to users with monitors:read.
	TypeMonitorUpdated = "monitor.updated"
	// TypeAlertCreated: an alert event was recorded for the node (data: alert_type). Sent to users with
	// alerts:read.
	TypeAlertCreated = "alert.created"
	// TypeAppMigrationUpdated: an app migration from or to the node changed step (data: migration_id,
	// app_name, status). Sent to users with containers:read.
	TypeAppMigrationUpdated = "app_migration.updated"
	// TypeDBReplicationUpdated: a database replication group with its primary, replica or an access point on
	// the node changed
	// (data: group_id, status, step). Sent to users with containers:read.
	TypeDBReplicationUpdated = "db_replication.updated"
	// TypeNodeTunnelUpdated: the node reported the status of its Cloudflare Tunnel (no data: reload
	// GET /v1/nodes/{nodeId}/cloudflare-tunnel). Sent to users with network:read.
	TypeNodeTunnelUpdated = "node_tunnel.updated"
)

// Event is a change on a node.
type Event struct {
	Type   string         `json:"type"`
	NodeID string         `json:"node_id"`
	Data   map[string]any `json:"data,omitempty"`
}

// redisChannel carries every event when REST and gRPC run as separate processes.
const redisChannel = "events:nodes"

// subscriberBuffer is how many events a slow stream may fall behind before new ones are dropped for it.
const subscriberBuffer = 64

// Bus publishes events and fans them out to subscribers. With Redis, events go through it, so a REST
// process sees what the gRPC process publishes; without Redis (one process), they stay in memory. A nil
// *Bus is valid and drops everything.
type Bus struct {
	rdb  *redis.Client
	mu   sync.Mutex
	subs map[chan Event]struct{}
}

// NewBus returns a bus over Redis, or an in-memory one when rdb is nil.
func NewBus(rdb *redis.Client) *Bus {
	return &Bus{rdb: rdb, subs: map[chan Event]struct{}{}}
}

// Publish sends an event without blocking; delivery is best effort.
func (b *Bus) Publish(e Event) {
	if b == nil || e.Type == "" || e.NodeID == "" {
		return
	}
	if b.rdb != nil {
		data, err := json.Marshal(e)
		if err != nil {
			return
		}
		if err := b.rdb.Publish(context.Background(), redisChannel, data).Err(); err != nil {
			log.Printf("[WARN] events: publish %s: %v", e.Type, err)
		}
		return
	}
	b.fanOut(e)
}

func (b *Bus) fanOut(e Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs {
		select {
		case ch <- e:
		default: // the subscriber is not keeping up; it reloads on the next event anyway
		}
	}
}

// Subscribe returns a channel with every event published from now on, until ctx ends or cancel is called.
func (b *Bus) Subscribe(ctx context.Context) (<-chan Event, func()) {
	out := make(chan Event, subscriberBuffer)
	if b == nil {
		return out, func() {}
	}
	if b.rdb != nil {
		ctx, cancel := context.WithCancel(ctx)
		pubsub := b.rdb.Subscribe(ctx, redisChannel)
		go func() {
			defer pubsub.Close()
			msgs := pubsub.Channel()
			for {
				select {
				case <-ctx.Done():
					return
				case msg, ok := <-msgs:
					if !ok {
						return
					}
					var e Event
					if json.Unmarshal([]byte(msg.Payload), &e) != nil {
						continue
					}
					select {
					case out <- e:
					default:
					}
				}
			}
		}()
		return out, cancel
	}

	b.mu.Lock()
	b.subs[out] = struct{}{}
	b.mu.Unlock()
	var once sync.Once
	cancel := func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.subs, out)
			b.mu.Unlock()
		})
	}
	go func() {
		<-ctx.Done()
		cancel()
	}()
	return out, cancel
}
