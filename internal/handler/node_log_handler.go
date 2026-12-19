// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/redis/go-redis/v9"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	grpcserver "github.com/arturo/autohost-cloud-api/internal/grpc"
	pb "github.com/arturo/autohost-cloud-api/internal/grpc/nodepb"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
)

// NodeLogHandler streams real-time system logs from a node to the browser via
// Server-Sent Events (SSE).  The client must supply a valid user JWT.
type NodeLogHandler struct {
	grpc    *grpcserver.NodeAgentServer
	nodeSvc *node.NodeService
	redis   *redis.Client
	rbacSvc *identity.RBACService
}

func (h *NodeLogHandler) SetRBACService(rbac *identity.RBACService) {
	h.rbacSvc = rbac
}

func NewNodeLogHandler(grpc *grpcserver.NodeAgentServer, nodeSvc *node.NodeService, redis *redis.Client) *NodeLogHandler {
	return &NodeLogHandler{grpc: grpc, nodeSvc: nodeSvc, redis: redis}
}

func (h *NodeLogHandler) Routes() http.Handler {
	r := chi.NewRouter()
	r.Group(func(protected chi.Router) {
		protected.Use(middleware.Auth)
		protected.With(h.nodePerm(identity.PermLogsRead)).Get("/{nodeId}/stream", h.streamLogs)
	})
	return r
}

// sseLogEntry is the JSON payload sent on each SSE event.
type sseLogEntry struct {
	TimestampUs int64  `json:"timestamp_us"`
	Unit        string `json:"unit"`
	Message     string `json:"message"`
}

// maxLogStreamLines caps the journal lines the agent sends before following the log.
const maxLogStreamLines = 5000

func (h *NodeLogHandler) streamLogs(w http.ResponseWriter, r *http.Request) {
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
		if !checkNodeAccess(r.Context(), h.rbacSvc, n, claims.UserID, identity.PermLogsRead) {
			response.RespondError(w, http.StatusForbidden, "forbidden")
			return
		}
	}

	// Optional query params. lines is capped so a huge value cannot make the agent send the whole journal.
	unit := r.URL.Query().Get("unit") // e.g. "autohost-agent" or "" = all
	lines := int32(100)
	if lq := r.URL.Query().Get("lines"); lq != "" {
		if n, err := strconv.Atoi(lq); err == nil && n >= 0 {
			lines = int32(min(n, maxLogStreamLines))
		}
	}

	// SSE headers — disable buffering.
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // nginx passthrough

	flusher, ok := w.(http.Flusher)
	if !ok {
		response.RespondError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}

	// Remove the server-wide WriteTimeout for this long-lived SSE connection.
	// Without this, net/http kills the stream after WriteTimeout (30 s).
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})

	log.Printf("[SSE] log stream started for node %s (unit=%q lines=%d)", nodeID, unit, lines)

	// Send an initial keepalive comment so the browser confirms the connection.
	fmt.Fprintf(w, ": connected\n\n")
	flusher.Flush()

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

		// Subscribe to logs for this node
		pubsub := h.redis.Subscribe(r.Context(), fmt.Sprintf("nodes:%s:logs", nodeID))
		defer pubsub.Close()
		redisCh := pubsub.Channel()

		// Request gRPC server to start streaming logs for this node
		cmdPayload, _ := json.Marshal(map[string]any{
			"action": "start",
			"unit":   unit,
			"lines":  lines,
		})
		_ = h.redis.Publish(r.Context(), fmt.Sprintf("nodes:%s:logs:cmd", nodeID), cmdPayload).Err()

		defer func() {
			stopPayload, _ := json.Marshal(map[string]any{
				"action": "stop",
			})
			_ = h.redis.Publish(context.Background(), fmt.Sprintf("nodes:%s:logs:cmd", nodeID), stopPayload).Err()
		}()

		keepalive := time.NewTicker(5 * time.Second)
		defer keepalive.Stop()

		for {
			select {
			case <-r.Context().Done():
				log.Printf("[SSE] log stream closed for node %s", nodeID)
				return

			case <-keepalive.C:
				if _, err := fmt.Fprintf(w, ": ping\n\n"); err != nil {
					log.Printf("[SSE] log stream client disconnected for node %s", nodeID)
					return
				}
				flusher.Flush()

			case msg, ok := <-redisCh:
				if !ok {
					return
				}
				if _, err := fmt.Fprintf(w, "data: %s\n\n", msg.Payload); err != nil {
					log.Printf("[SSE] log stream write error for node %s: %v", nodeID, err)
					return
				}
				flusher.Flush()
			}
		}
	}

	// 2. In-memory broker fallback (local dev / monolith mode without Redis)
	if h.grpc == nil {
		response.RespondError(w, http.StatusServiceUnavailable, "node streaming not available")
		return
	}

	// Subscribe — this also asks the agent to start streaming if needed.
	ch, cancel := h.grpc.SubscribeToNodeLogs(nodeID, unit, lines)
	defer cancel()

	// Verify the node actually has a live gRPC stream.
	if !h.grpc.IsNodeConnected(nodeID) {
		fmt.Fprintf(w, "event: server-error\ndata: {\"message\":\"node not connected via gRPC — is the agent running?\"}\n\n")
		flusher.Flush()
	}

	// Use a Ticker instead of time.After to avoid creating a new timer (and its
	// associated goroutine) on every iteration of the select loop.
	keepalive := time.NewTicker(5 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			log.Printf("[SSE] log stream closed for node %s", nodeID)
			return

		case entry, ok := <-ch:
			if !ok {
				// Subscription was cancelled from the server side.
				return
			}
			if err := writeSSELogEntry(w, entry); err != nil {
				log.Printf("[SSE] write error for node %s: %v", nodeID, err)
				return
			}
			flusher.Flush()

		case <-keepalive.C:
			// Keepalive comment — also detects a closed client connection within 5 s.
			if _, err := fmt.Fprintf(w, ": ping\n\n"); err != nil {
				log.Printf("[SSE] client disconnected for node %s", nodeID)
				return
			}
			flusher.Flush()
		}
	}
}

func writeSSELogEntry(w http.ResponseWriter, e *pb.LogEntryPayload) error {
	payload := sseLogEntry{
		TimestampUs: e.GetTimestampUs(),
		Unit:        e.GetUnit(),
		Message:     e.GetMessage(),
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "data: %s\n\n", data)
	return err
}

// nodePerm returns the route-level node authorization middleware (see requireNodePerm).
func (h *NodeLogHandler) nodePerm(perm string) func(http.Handler) http.Handler {
	return requireNodePerm(func() *identity.RBACService { return h.rbacSvc }, perm)
}
