// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/arturo/autohost-cloud-api/internal/core/dbreplication"
	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
)

// dbReplicator is the part of dbreplication.Service the handler uses.
type dbReplicator interface {
	Create(req dbreplication.CreateRequest) (*dbreplication.Group, error)
	Get(userID, id string) (*dbreplication.Group, error)
	List(userID string) ([]*dbreplication.Group, error)
	Promote(userID, id string) (*dbreplication.Group, error)
	MakeAsync(userID, id string) (*dbreplication.Group, error)
	Switch(userID, id string) (*dbreplication.Group, error)
	CreateEndpoint(userID, groupID string, req dbreplication.EndpointRequest) (*dbreplication.Endpoint, error)
	GetEndpoint(userID, groupID, endpointID string) (*dbreplication.Group, *dbreplication.Endpoint, error)
	UpdateEndpoint(userID, groupID, endpointID string, req dbreplication.EndpointRequest) (*dbreplication.Endpoint, error)
	DeleteEndpoint(userID, groupID, endpointID string) error
	Delete(userID, id string, deleteVolume bool) (*dbreplication.Group, error)
}

// DBReplicationHandler keeps replicas of PostgreSQL containers on other nodes (/v1/db-replication/groups).
// Groups belong to the user who created them; every action also checks the user's permissions on both
// nodes, which may have changed since.
type DBReplicationHandler struct {
	svc     dbReplicator
	rbacSvc *identity.RBACService
}

func NewDBReplicationHandler(svc *dbreplication.Service) *DBReplicationHandler {
	return &DBReplicationHandler{svc: svc}
}

func (h *DBReplicationHandler) SetRBACService(rbac *identity.RBACService) {
	h.rbacSvc = rbac
}

// Routes is mounted under /db-replication/groups.
func (h *DBReplicationHandler) Routes() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.Auth)
	r.Use(requirePlanFeature(identity.FeatureClusters))
	r.Post("/", h.create)
	r.Get("/", h.list)
	r.Get("/{groupId}", h.get)
	r.Post("/{groupId}/promote", h.promote)
	r.Post("/{groupId}/async", h.makeAsync)
	r.Post("/{groupId}/switch", h.switchRoles)
	r.Post("/{groupId}/endpoints", h.createEndpoint)
	r.Patch("/{groupId}/endpoints/{endpointId}", h.updateEndpoint)
	r.Delete("/{groupId}/endpoints/{endpointId}", h.deleteEndpoint)
	r.Delete("/{groupId}", h.delete)
	return r
}

// hasNodePerms checks perm on every node; a missing node or a failed check deny.
func (h *DBReplicationHandler) hasNodePerms(r *http.Request, userID, perm string, nodeIDs ...string) bool {
	if h.rbacSvc == nil {
		return false
	}
	for _, nodeID := range nodeIDs {
		ok, err := h.rbacSvc.HasNodePermission(r.Context(), userID, nodeID, perm)
		if err != nil {
			log.Printf("[AUTHZ] permission check %s on node %s for user %s failed: %v", perm, nodeID, userID, err)
		}
		if err != nil || !ok {
			return false
		}
	}
	return true
}

type createDBReplicaRequest struct {
	NodeID         string `json:"node_id"`
	Container      string `json:"container"`
	ReplicaNodeID  string `json:"replica_node_id"`
	Mode           string `json:"mode"`
	PublishReplica bool   `json:"publish_replica"`
	WalKeepLimitMB int    `json:"wal_keep_limit_mb"`
}

// create starts setting up a replica. It copies the whole database to another node and changes who may
// connect to the primary, so it needs terminal:exec on both nodes, like reading the database from a shell.
// POST /v1/db-replication/groups
func (h *DBReplicationHandler) create(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var req createDBReplicaRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if _, err := uuid.Parse(req.NodeID); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid node_id")
		return
	}
	if _, err := uuid.Parse(req.ReplicaNodeID); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid replica_node_id")
		return
	}
	if !h.hasNodePerms(r, claims.UserID, identity.PermTerminalExec, req.NodeID, req.ReplicaNodeID) {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}
	g, err := h.svc.Create(dbreplication.CreateRequest{
		UserID: claims.UserID, PrimaryNodeID: req.NodeID, Container: req.Container, ReplicaNodeID: req.ReplicaNodeID,
		Mode: dbreplication.Mode(req.Mode), PublishReplica: req.PublishReplica, WalKeepLimitMB: req.WalKeepLimitMB,
	})
	if err != nil {
		h.respondError(w, "create", err)
		return
	}
	response.RespondJSON(w, http.StatusAccepted, g)
}

// list returns the user's groups whose nodes the user can still see.
// GET /v1/db-replication/groups
func (h *DBReplicationHandler) list(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	groups, err := h.svc.List(claims.UserID)
	if err != nil {
		log.Printf("[ERROR] db replication: list for user %s: %v", claims.UserID, err)
		response.RespondError(w, http.StatusInternalServerError, "could not list replication groups")
		return
	}
	visible := make([]*dbreplication.Group, 0, len(groups))
	for _, g := range groups {
		if h.hasNodePerms(r, claims.UserID, identity.PermContainersRead, g.PrimaryNodeID, g.ReplicaNodeID) {
			visible = append(visible, g)
		}
	}
	response.RespondJSON(w, http.StatusOK, visible)
}

// group loads a group of the user and checks perm on both nodes: another user's group is not found, and a
// group on nodes the user lost access to is forbidden.
func (h *DBReplicationHandler) group(w http.ResponseWriter, r *http.Request, perm string) (string, *dbreplication.Group, bool) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return "", nil, false
	}
	g, err := h.svc.Get(claims.UserID, chi.URLParam(r, "groupId"))
	if err != nil {
		h.respondError(w, "get", err)
		return "", nil, false
	}
	if !h.hasNodePerms(r, claims.UserID, perm, g.PrimaryNodeID, g.ReplicaNodeID) {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return "", nil, false
	}
	return claims.UserID, g, true
}

// get returns a group.
// GET /v1/db-replication/groups/{groupId}
func (h *DBReplicationHandler) get(w http.ResponseWriter, r *http.Request) {
	if _, g, ok := h.group(w, r, identity.PermContainersRead); ok {
		response.RespondJSON(w, http.StatusOK, g)
	}
}

// promote turns the replica into a read-write database of its own.
// POST /v1/db-replication/groups/{groupId}/promote
func (h *DBReplicationHandler) promote(w http.ResponseWriter, r *http.Request) {
	userID, g, ok := h.group(w, r, identity.PermContainersDeploy)
	if !ok {
		return
	}
	g, err := h.svc.Promote(userID, g.ID)
	if err != nil {
		h.respondError(w, "promote", err)
		return
	}
	response.RespondJSON(w, http.StatusAccepted, g)
}

// makeAsync stops the primary waiting for the replica on every commit.
// POST /v1/db-replication/groups/{groupId}/async
func (h *DBReplicationHandler) makeAsync(w http.ResponseWriter, r *http.Request) {
	userID, g, ok := h.group(w, r, identity.PermContainersDeploy)
	if !ok {
		return
	}
	g, err := h.svc.MakeAsync(userID, g.ID)
	if err != nil {
		h.respondError(w, "make async", err)
		return
	}
	response.RespondJSON(w, http.StatusAccepted, g)
}

// switchRoles swaps the primary and the replica: the primary stops, the replica is promoted and the old
// primary follows it.
// POST /v1/db-replication/groups/{groupId}/switch
func (h *DBReplicationHandler) switchRoles(w http.ResponseWriter, r *http.Request) {
	userID, g, ok := h.group(w, r, identity.PermContainersDeploy)
	if !ok {
		return
	}
	g, err := h.svc.Switch(userID, g.ID)
	if err != nil {
		h.respondError(w, "switch the roles of", err)
		return
	}
	response.RespondJSON(w, http.StatusAccepted, g)
}

type endpointRequest struct {
	NodeID      string   `json:"node_id"`
	Alias       string   `json:"alias"`
	Networks    []string `json:"networks"`
	PublishPort string   `json:"publish_port"`
}

func decodeEndpointRequest(w http.ResponseWriter, r *http.Request) (endpointRequest, bool) {
	var req endpointRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid request body")
		return req, false
	}
	return req, true
}

// createEndpoint adds an access point: a proxy on a node that forwards to the cluster's primary. It
// needs containers:deploy on that node, where it runs a container and joins the apps' networks.
// POST /v1/db-replication/groups/{groupId}/endpoints
func (h *DBReplicationHandler) createEndpoint(w http.ResponseWriter, r *http.Request) {
	userID, g, ok := h.group(w, r, identity.PermContainersRead)
	if !ok {
		return
	}
	req, ok := decodeEndpointRequest(w, r)
	if !ok {
		return
	}
	if _, err := uuid.Parse(req.NodeID); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid node_id")
		return
	}
	if !h.hasNodePerms(r, userID, identity.PermContainersDeploy, req.NodeID) {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}
	e, err := h.svc.CreateEndpoint(userID, g.ID, dbreplication.EndpointRequest{
		NodeID: req.NodeID, Alias: req.Alias, Networks: req.Networks, PublishPort: req.PublishPort,
	})
	if err != nil {
		h.respondError(w, "add an access point to", err)
		return
	}
	response.RespondJSON(w, http.StatusAccepted, e)
}

// endpoint loads an access point of a group of the user and checks containers:deploy on its node.
func (h *DBReplicationHandler) endpoint(w http.ResponseWriter, r *http.Request) (string, *dbreplication.Group, *dbreplication.Endpoint, bool) {
	userID, g, ok := h.group(w, r, identity.PermContainersRead)
	if !ok {
		return "", nil, nil, false
	}
	_, e, err := h.svc.GetEndpoint(userID, g.ID, chi.URLParam(r, "endpointId"))
	if err != nil {
		h.respondError(w, "get the access point of", err)
		return "", nil, nil, false
	}
	if !h.hasNodePerms(r, userID, identity.PermContainersDeploy, e.NodeID) {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return "", nil, nil, false
	}
	return userID, g, e, true
}

// updateEndpoint changes the networks and published port of an access point.
// PATCH /v1/db-replication/groups/{groupId}/endpoints/{endpointId}
func (h *DBReplicationHandler) updateEndpoint(w http.ResponseWriter, r *http.Request) {
	userID, g, e, ok := h.endpoint(w, r)
	if !ok {
		return
	}
	req, ok := decodeEndpointRequest(w, r)
	if !ok {
		return
	}
	e, err := h.svc.UpdateEndpoint(userID, g.ID, e.ID, dbreplication.EndpointRequest{Networks: req.Networks, PublishPort: req.PublishPort})
	if err != nil {
		h.respondError(w, "change the access point of", err)
		return
	}
	response.RespondJSON(w, http.StatusAccepted, e)
}

// deleteEndpoint removes an access point and its proxy.
// DELETE /v1/db-replication/groups/{groupId}/endpoints/{endpointId}
func (h *DBReplicationHandler) deleteEndpoint(w http.ResponseWriter, r *http.Request) {
	userID, g, e, ok := h.endpoint(w, r)
	if !ok {
		return
	}
	if err := h.svc.DeleteEndpoint(userID, g.ID, e.ID); err != nil {
		h.respondError(w, "remove the access point of", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// delete removes the replica and the primary's replication settings; delete_volume=true also deletes the
// replica's data.
// DELETE /v1/db-replication/groups/{groupId}
func (h *DBReplicationHandler) delete(w http.ResponseWriter, r *http.Request) {
	userID, g, ok := h.group(w, r, identity.PermContainersDeploy)
	if !ok {
		return
	}
	deleteVolume := false
	switch r.URL.Query().Get("delete_volume") {
	case "", "false":
	case "true":
		deleteVolume = true
	default:
		response.RespondError(w, http.StatusBadRequest, "delete_volume must be true or false")
		return
	}
	g, err := h.svc.Delete(userID, g.ID, deleteVolume)
	if err != nil {
		h.respondError(w, "delete", err)
		return
	}
	response.RespondJSON(w, http.StatusAccepted, g)
}

func (h *DBReplicationHandler) respondError(w http.ResponseWriter, op string, err error) {
	// Sentinel messages are safe to return.
	switch {
	case errors.Is(err, dbreplication.ErrGroupNotFound):
		response.RespondError(w, http.StatusNotFound, dbreplication.ErrGroupNotFound.Error())
	case errors.Is(err, dbreplication.ErrEndpointNotFound):
		response.RespondError(w, http.StatusNotFound, dbreplication.ErrEndpointNotFound.Error())
	case errors.Is(err, dbreplication.ErrInvalidMode),
		errors.Is(err, dbreplication.ErrInvalidWalKeepLimit),
		errors.Is(err, dbreplication.ErrInvalidContainer),
		errors.Is(err, dbreplication.ErrSameNode),
		errors.Is(err, dbreplication.ErrInvalidNetworks),
		errors.Is(err, dbreplication.ErrInvalidPublishPort),
		errors.Is(err, dbreplication.ErrEndpointNoListener):
		response.RespondError(w, http.StatusBadRequest, sentinelMessage(err))
	case errors.Is(err, dbreplication.ErrPrimaryInUse),
		errors.Is(err, dbreplication.ErrNodeOffline),
		errors.Is(err, dbreplication.ErrNodeWithoutVPN),
		errors.Is(err, dbreplication.ErrNotPromotable),
		errors.Is(err, dbreplication.ErrNotSync),
		errors.Is(err, dbreplication.ErrBusy),
		errors.Is(err, dbreplication.ErrNotSwitchable),
		errors.Is(err, dbreplication.ErrSwitched),
		errors.Is(err, dbreplication.ErrEndpointExists),
		errors.Is(err, dbreplication.ErrGroupClosed):
		response.RespondError(w, http.StatusConflict, sentinelMessage(err))
	case errors.Is(err, dbreplication.ErrEncryptionUnavailable):
		response.RespondError(w, http.StatusServiceUnavailable, dbreplication.ErrEncryptionUnavailable.Error())
	default:
		log.Printf("[ERROR] db replication: %s: %v", op, err)
		response.RespondError(w, http.StatusInternalServerError, "could not "+op+" the replication group")
	}
}

// sentinelMessage returns the message of the dbreplication sentinel err wraps, without what was added to it.
func sentinelMessage(err error) string {
	for _, s := range []error{
		dbreplication.ErrInvalidMode, dbreplication.ErrInvalidWalKeepLimit, dbreplication.ErrInvalidContainer,
		dbreplication.ErrSameNode, dbreplication.ErrPrimaryInUse, dbreplication.ErrNodeOffline,
		dbreplication.ErrNodeWithoutVPN, dbreplication.ErrNotPromotable, dbreplication.ErrNotSync, dbreplication.ErrBusy,
		dbreplication.ErrNotSwitchable, dbreplication.ErrSwitched, dbreplication.ErrInvalidNetworks,
		dbreplication.ErrInvalidPublishPort, dbreplication.ErrEndpointNoListener, dbreplication.ErrEndpointExists,
		dbreplication.ErrGroupClosed,
	} {
		if errors.Is(err, s) {
			return s.Error()
		}
	}
	return "invalid request"
}
