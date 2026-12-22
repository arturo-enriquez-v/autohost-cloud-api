// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/events"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
)

// How often a stream reloads which nodes the user can see (grants change, nodes are added or deleted),
// and how often at most an event from an unknown node (a node enrolled after the stream opened) triggers
// an early reload.
const (
	eventsVisibilityRefresh = time.Minute
	eventsUnknownNodeReload = 10 * time.Second
	eventsKeepalive         = 30 * time.Second
)

// EventsHandler streams change notifications about the nodes a user can see (GET /v1/events), so the
// panel reloads what changed instead of polling.
type EventsHandler struct {
	bus     *events.Bus
	rbacSvc *identity.RBACService
	nodeSvc *node.NodeService
}

func NewEventsHandler(bus *events.Bus, rbacSvc *identity.RBACService, nodeSvc *node.NodeService) *EventsHandler {
	return &EventsHandler{bus: bus, rbacSvc: rbacSvc, nodeSvc: nodeSvc}
}

func (h *EventsHandler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.Auth)
	r.Get("/", h.Stream)
	return r
}

// eventPermission is the node permission a user needs to receive each event type. Monitor results carry
// the check's message, so they need monitors:read, not just node:read.
var eventPermission = map[string]string{
	events.TypeNodeStatus:     identity.PermNodeRead,
	events.TypeJobUpdated:     identity.PermNodeRead,
	events.TypeMonitorUpdated: identity.PermMonitorsRead,
	events.TypeAlertCreated:   identity.PermAlertsRead,

	events.TypeAppMigrationUpdated:  identity.PermContainersRead,
	events.TypeDBReplicationUpdated: identity.PermContainersRead,
	events.TypeNodeTunnelUpdated:    identity.PermNetworkRead,
}

// visibleNodes holds the user's permissions on each node a stream may report on; all nodes and
// permissions for admins.
type visibleNodes struct {
	mu       sync.RWMutex
	all      bool
	perms    map[string][]string
	loadedAt time.Time
}

// has reports whether the user can read the node at all.
func (v *visibleNodes) has(id string) bool {
	v.mu.RLock()
	defer v.mu.RUnlock()
	_, ok := v.perms[id]
	return v.all || ok
}

// allows reports whether the user may receive an event of this type about the node. Unknown types are
// never sent.
func (v *visibleNodes) allows(id, eventType string) bool {
	perm, known := eventPermission[eventType]
	if !known {
		return false
	}
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.all {
		return true
	}
	p, ok := v.perms[id]
	return ok && identity.HasPermission(p, perm)
}

// load computes which nodes the user can read, with the batch permission resolver.
func (h *EventsHandler) load(ctx context.Context, userID string, v *visibleNodes) error {
	all := checkAdminAccess(ctx, h.rbacSvc, userID)
	perms := map[string][]string{}
	if !all {
		resolver, err := h.rbacSvc.NodePermissionsResolver(ctx, userID)
		if err != nil {
			return err
		}
		nodes, err := h.nodeSvc.GetAll()
		if err != nil {
			return err
		}
		for _, n := range nodes {
			if _, p, ok := resolver.Permissions(identity.NodeRef{ID: n.ID, OwnerID: n.OwnerID, ProjectID: n.ProjectID}); ok && identity.HasPermission(p, identity.PermNodeRead) {
				perms[n.ID] = p
			}
		}
	}
	v.mu.Lock()
	v.all, v.perms, v.loadedAt = all, perms, time.Now()
	v.mu.Unlock()
	return nil
}

// Stream sends `event: <type>` / `data: <json>` messages for the caller's nodes until the client leaves.
func (h *EventsHandler) Stream(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.RequireUserID(w, r)
	if !ok {
		return
	}
	if h.bus == nil || h.rbacSvc == nil || h.nodeSvc == nil {
		response.RespondError(w, http.StatusServiceUnavailable, "event stream not available")
		return
	}
	visible := &visibleNodes{}
	if err := h.load(r.Context(), userID, visible); err != nil {
		log.Printf("[ERROR] events: load visible nodes for %s: %v", userID, err)
		response.RespondError(w, http.StatusInternalServerError, "could not open the event stream")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		response.RespondError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	// Long-lived stream: lift the server's write timeout.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})

	ch, cancel := h.bus.Subscribe(r.Context())
	defer cancel()

	fmt.Fprint(w, "event: ready\ndata: {}\n\n")
	flusher.Flush()

	keepalive := time.NewTicker(eventsKeepalive)
	defer keepalive.Stop()
	refresh := time.NewTicker(eventsVisibilityRefresh)
	defer refresh.Stop()
	var lastUnknownReload time.Time

	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case <-refresh.C:
			if err := h.load(r.Context(), userID, visible); err != nil {
				log.Printf("[WARN] events: reload visible nodes for %s: %v", userID, err)
			}
		case e, ok := <-ch:
			if !ok {
				return
			}
			if !visible.has(e.NodeID) && time.Since(lastUnknownReload) >= eventsUnknownNodeReload {
				lastUnknownReload = time.Now()
				if err := h.load(r.Context(), userID, visible); err != nil {
					log.Printf("[WARN] events: reload visible nodes for %s: %v", userID, err)
				}
			}
			if !visible.allows(e.NodeID, e.Type) {
				continue
			}
			data, err := json.Marshal(e)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.Type, data); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
