// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"fmt"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/redis/go-redis/v9"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	grpcserver "github.com/arturo/autohost-cloud-api/internal/grpc"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/platform"
)

// NodeContainerHandler streams real-time Docker container list snapshots from a
// node to the browser via Server-Sent Events (SSE) and serves metric history.
type NodeContainerHandler struct {
	grpc               *grpcserver.NodeAgentServer
	nodeSvc            *node.NodeService
	containerMetricSvc *node.ContainerMetricService
	settingSvc         *node.ContainerSettingService
	redis              *redis.Client
	rbacSvc            *identity.RBACService

	// snapshots and snapshotTimeout override how listContainers reaches the agent (tests only).
	snapshots       containerSnapshotSource
	snapshotTimeout time.Duration
}

func (h *NodeContainerHandler) SetRBACService(rbac *identity.RBACService) {
	h.rbacSvc = rbac
}

func NewNodeContainerHandler(
	grpc *grpcserver.NodeAgentServer,
	nodeSvc *node.NodeService,
	containerMetricSvc *node.ContainerMetricService,
	settingSvc *node.ContainerSettingService,
	redis *redis.Client,
) *NodeContainerHandler {
	return &NodeContainerHandler{
		grpc:               grpc,
		nodeSvc:            nodeSvc,
		containerMetricSvc: containerMetricSvc,
		settingSvc:         settingSvc,
		redis:              redis,
	}
}

func (h *NodeContainerHandler) Routes() http.Handler {
	r := chi.NewRouter()
	r.Group(func(protected chi.Router) {
		protected.Use(middleware.Auth)
		protected.With(h.nodePerm(identity.PermContainersRead)).Get("/{nodeId}", h.listContainers)
		protected.With(h.nodePerm(identity.PermContainersRead)).Get("/{nodeId}/stream", h.streamContainers)
		protected.With(h.nodePerm(identity.PermContainersRead)).Get("/{nodeId}/metrics", h.getContainerMetrics)
		protected.With(h.nodePerm(identity.PermContainersRead)).Get("/{nodeId}/settings", h.getContainerSettings)
		protected.With(h.nodePerm(identity.PermContainersSettings)).Put("/{nodeId}/settings", h.updateContainerSettings)
	})
	return r
}

// sseContainerInfo is the JSON shape of one container in the SSE event.
type sseContainerInfo struct {
	ID      string             `json:"id"`
	Name    string             `json:"name"`
	Image   string             `json:"image"`
	State   string             `json:"state"`
	Status  string             `json:"status"`
	CPU     string             `json:"cpu,omitempty"`
	Mem     string             `json:"mem,omitempty"`
	MemPerc string             `json:"mem_perc,omitempty"`
	Ports   []sseContainerPort `json:"ports,omitempty"`
}

// sseContainerPort is a container port published on the host.
type sseContainerPort struct {
	Public   uint32 `json:"public"`
	Private  uint32 `json:"private"`
	Protocol string `json:"protocol"`
}

// sseContainerList is the top-level SSE data payload.
type sseContainerList struct {
	Containers []sseContainerInfo `json:"containers"`
	Error      string             `json:"error,omitempty"`
}

// streamContainers opens an SSE stream that fans out Docker container list
// snapshots pushed by the node agent whenever the container state changes.
func (h *NodeContainerHandler) streamContainers(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	nodeID := chi.URLParam(r, "nodeId")

	// Verify the user has containers:read permission on the node.
	n, err := h.nodeSvc.GetByID(nodeID)
	if err != nil || n == nil {
		response.RespondError(w, http.StatusNotFound, "node not found")
		return
	}
	if !checkNodeAccess(r.Context(), h.rbacSvc, n, claims.UserID, identity.PermContainersRead) {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}

	// SSE headers — disable proxy buffering.
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, ok := w.(http.Flusher)
	if !ok {
		response.RespondError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}

	// Remove the server-wide WriteTimeout for this long-lived SSE connection.
	// Without this, net/http kills the stream after WriteTimeout (30 s).
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})

	log.Printf("[SSE] container stream started for node %s", nodeID)

	fmt.Fprintf(w, ": connected\n\n")
	flusher.Flush()

	keepalive := time.NewTicker(30 * time.Second)
	defer keepalive.Stop()

	// 1. Decoupled streaming via Redis Pub/Sub (supports distributed Cloud Run + VM gRPC)
	if h.redis != nil {
		isOnline := false
		if val, err := h.redis.Exists(r.Context(), fmt.Sprintf("nodes:%s:online", nodeID)).Result(); err == nil && val > 0 {
			isOnline = true
		} else if h.grpc != nil && h.grpc.IsNodeConnected(nodeID) {
			isOnline = true
		}

		if !isOnline {
			fmt.Fprintf(w, "event: server-error\ndata: {\"message\":\"node not connected via gRPC — is the agent running?\"}\n\n")
			flusher.Flush()
		}

		// Send cached snapshot immediately if available so UI doesn't flicker empty
		if cached, err := h.redis.Get(r.Context(), fmt.Sprintf("nodes:%s:containers:latest", nodeID)).Result(); err == nil && cached != "" {
			fmt.Fprintf(w, "event: containers\ndata: %s\n\n", cached)
			flusher.Flush()
		}

		// Subscribe to container updates for this node
		channel := platform.ContainerStreamChannel(nodeID)
		pubsub := h.redis.Subscribe(r.Context(), channel)
		redisCh := pubsub.Channel()
		// Leave the channel first, then ask to stop only if nobody else (another tab) is still listening:
		// the stop applies to the whole node, not to this tab.
		defer stopContainerStreamIfIdle(h.redis, pubsub, nodeID)

		// Request gRPC server to start streaming containers for this node
		_ = h.redis.Publish(r.Context(), channel+":cmd", "start").Err()

		for {
			select {
			case <-r.Context().Done():
				log.Printf("[SSE] container stream closed for node %s", nodeID)
				return

			case <-keepalive.C:
				if _, err := fmt.Fprintf(w, ": ping\n\n"); err != nil {
					log.Printf("[SSE] container stream client disconnected for node %s", nodeID)
					return
				}
				flusher.Flush()

			case msg, ok := <-redisCh:
				if !ok {
					return
				}
				if _, err := fmt.Fprintf(w, "event: containers\ndata: %s\n\n", msg.Payload); err != nil {
					log.Printf("[SSE] container stream write error for node %s: %v", nodeID, err)
					return
				}
				flusher.Flush()
			}
		}
	}

	// 2. In-memory broker fallback (local dev / monolith mode)
	if h.grpc != nil {
		ch, cancel := h.grpc.SubscribeToContainers(nodeID)
		defer cancel()

		if !h.grpc.IsNodeConnected(nodeID) {
			fmt.Fprintf(w, "event: server-error\ndata: {\"message\":\"node not connected via gRPC — is the agent running?\"}\n\n")
			flusher.Flush()
		}

		for {
			select {
			case <-r.Context().Done():
				log.Printf("[SSE] container stream closed for node %s", nodeID)
				return

			case <-keepalive.C:
				if _, err := fmt.Fprintf(w, ": ping\n\n"); err != nil {
					log.Printf("[SSE] container stream client disconnected for node %s", nodeID)
					return
				}
				flusher.Flush()

			case snapshot, ok := <-ch:
				if !ok {
					return
				}
				data, _ := json.Marshal(containerListFromPayload(snapshot))
				if _, err := fmt.Fprintf(w, "event: containers\ndata: %s\n\n", data); err != nil {
					log.Printf("[SSE] container stream write error for node %s: %v", nodeID, err)
					return
				}
				flusher.Flush()
			}
		}
	}
}

// getContainerMetrics returns aggregated historical metrics for a specific container on a node.
func (h *NodeContainerHandler) getContainerMetrics(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	nodeID := chi.URLParam(r, "nodeId")
	n, err := h.nodeSvc.GetByID(nodeID)
	if err != nil || n == nil {
		response.RespondError(w, http.StatusNotFound, "node not found")
		return
	}
	if !checkNodeAccess(r.Context(), h.rbacSvc, n, claims.UserID, identity.PermContainersRead) {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}

	containerName := r.URL.Query().Get("container_name")
	if containerName == "" {
		containerName = r.URL.Query().Get("name")
	}
	containerID := r.URL.Query().Get("container_id")
	if containerID == "" {
		containerID = r.URL.Query().Get("containerId")
	}

	if containerName == "" && containerID == "" {
		response.RespondError(w, http.StatusBadRequest, "container_name or container_id parameter is required")
		return
	}

	fromTime := time.Now().Add(-7 * 24 * time.Hour)
	toTime := time.Now()

	if v := r.URL.Query().Get("from"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			fromTime = t
		}
	}
	if v := r.URL.Query().Get("to"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			toTime = t
		}
	}

	bucket := r.URL.Query().Get("bucket")
	if bucket == "" {
		bucket = "hour"
	}

	points, err := h.containerMetricSvc.GetHistory(node.ContainerHistoryParams{
		NodeID:        nodeID,
		ContainerName: containerName,
		ContainerID:   containerID,
		From:          fromTime,
		To:            toTime,
		Bucket:        bucket,
	})
	if err != nil {
		log.Printf("[ERROR] fetch container metrics history: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not fetch container metrics history")
		return
	}

	if points == nil {
		points = []*node.ContainerMetricHistoryPoint{}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(points)
}

type updateContainerSettingsRequest struct {
	SortOrder        []string        `json:"sort_order"`
	LockedContainers map[string]bool `json:"locked_containers"`
}

func (h *NodeContainerHandler) getContainerSettings(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	nodeID := chi.URLParam(r, "nodeId")
	if h.nodeSvc != nil {
		n, err := h.nodeSvc.GetByID(nodeID)
		if err != nil || n == nil {
			response.RespondError(w, http.StatusNotFound, "node not found")
			return
		}
		if !checkNodeAccess(r.Context(), h.rbacSvc, n, claims.UserID, identity.PermContainersRead) {
			response.RespondError(w, http.StatusForbidden, "forbidden")
			return
		}
	}

	if h.settingSvc == nil {
		response.RespondError(w, http.StatusServiceUnavailable, "service unavailable")
		return
	}

	settings, err := h.settingSvc.GetByNodeID(r.Context(), nodeID)
	if err != nil {
		log.Printf("[ERROR] get container settings for node %s: %v", nodeID, err)
		response.RespondError(w, http.StatusInternalServerError, "could not fetch container settings")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(settings)
}

func (h *NodeContainerHandler) updateContainerSettings(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	nodeID := chi.URLParam(r, "nodeId")
	if h.nodeSvc != nil {
		n, err := h.nodeSvc.GetByID(nodeID)
		if err != nil || n == nil {
			response.RespondError(w, http.StatusNotFound, "node not found")
			return
		}
		if !checkNodeAccess(r.Context(), h.rbacSvc, n, claims.UserID, identity.PermContainersSettings) {
			response.RespondError(w, http.StatusForbidden, "forbidden")
			return
		}
	}

	if h.settingSvc == nil {
		response.RespondError(w, http.StatusServiceUnavailable, "service unavailable")
		return
	}

	var req updateContainerSettingsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	saved, err := h.settingSvc.Save(r.Context(), nodeID, req.SortOrder, req.LockedContainers)
	if err != nil {
		log.Printf("[ERROR] update container settings for node %s: %v", nodeID, err)
		response.RespondError(w, http.StatusInternalServerError, "could not save container settings")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(saved)
}

// nodePerm returns the route-level node authorization middleware (see requireNodePerm).
func (h *NodeContainerHandler) nodePerm(perm string) func(http.Handler) http.Handler {
	return requireNodePerm(func() *identity.RBACService { return h.rbacSvc }, perm)
}
