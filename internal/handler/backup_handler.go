// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/arturo/autohost-cloud-api/internal/core/apps"
	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/jobs"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/dispatcher"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/platform"
	"github.com/go-chi/chi/v5"
)

type BackupHandler struct {
	backupSvc       *apps.BackupService
	nodeSvc         *node.NodeService
	rbacSvc         *identity.RBACService
	nodeFileHandler *NodeFileHandler
	files           *apps.BackupFileManager
	runner          *apps.BackupRunner
}

func (h *BackupHandler) SetRBACService(rbac *identity.RBACService) {
	h.rbacSvc = rbac
}

func NewBackupHandler(
	backupSvc *apps.BackupService,
	jobSvc *jobs.JobService,
	disp dispatcher.ParamDispatcher,
	nodeSvc *node.NodeService,
	nodeFileHandler *NodeFileHandler,
) *BackupHandler {
	bh := &BackupHandler{
		backupSvc:       backupSvc,
		nodeSvc:         nodeSvc,
		nodeFileHandler: nodeFileHandler,
	}
	// Only hand real (non-nil) dependencies to the file manager: a nil pointer wrapped in an interface
	// would look configured and panic on use.
	var nodes apps.BackupNodeLookup
	if nodeSvc != nil {
		nodes = nodeSvc
	}
	var files apps.SharedFileOps
	if nodeFileHandler != nil && nodeFileHandler.SharedFiles() != nil {
		files = nodeFileHandler.SharedFiles()
	}
	bh.files = apps.NewBackupFileManager(backupSvc, nodes, files)
	var jobDispatcher apps.BackupJobDispatcher
	if disp != nil {
		jobDispatcher = disp
	}
	bh.runner = apps.NewBackupRunner(backupSvc, jobSvc, jobDispatcher)
	// Replicating finished backups is wired in app.WireBackupReplication, which runs in every mode.
	return bh
}

func (h *BackupHandler) Routes(nodeAuthMiddleware func(http.Handler) http.Handler) chi.Router {
	r := chi.NewRouter()

	// 1. Node Agent endpoints (authenticated with node_token)
	r.Group(func(nodeRouter chi.Router) {
		if nodeAuthMiddleware != nil {
			nodeRouter.Use(nodeAuthMiddleware)
		}
		nodeRouter.Post("/upload/{nodeId}/{recordId}", h.UploadReplicatedBackup)
		nodeRouter.Get("/node-download/{nodeId}/{recordId}", h.DownloadForNode)
	})

	// 2. User frontend endpoints (authenticated with JWT)
	r.Group(func(userRouter chi.Router) {
		userRouter.Use(middleware.Auth)

		// Configs
		userRouter.With(h.nodePerm(identity.PermBackupsRead)).Get("/config/{nodeId}/{containerName}", h.GetConfig)
		userRouter.With(h.nodePerm(identity.PermBackupsManage)).Put("/config/{nodeId}/{containerName}", h.UpsertConfig)

		// Records
		userRouter.With(h.nodePerm(identity.PermBackupsRead)).Get("/records/{nodeId}/{containerName}", h.ListRecords)
		userRouter.Delete("/records/{recordId}", h.DeleteRecord)

		// Run / Restore / Download Actions
		userRouter.With(h.nodePerm(identity.PermBackupsCreate)).Post("/run/{nodeId}/{containerName}", h.RunManualBackup)
		userRouter.Post("/restore/{recordId}", h.RestoreBackup)
		userRouter.Get("/download/{recordId}", h.DownloadBackup)
		userRouter.Get("/storage-usage", h.GetStorageUsage)
	})

	return r
}

// ─── Config Handlers ────────────────────────────────────────────────────────

func (h *BackupHandler) GetConfig(w http.ResponseWriter, r *http.Request) {
	nodeID := chi.URLParam(r, "nodeId")
	containerName := chi.URLParam(r, "containerName")

	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if ok, err := h.rbacSvc.HasNodePermission(r.Context(), claims.UserID, nodeID, identity.PermBackupsRead); err != nil || !ok {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}

	cfg, err := h.backupSvc.GetConfigByContainer(nodeID, containerName)
	if err != nil {
		if err == apps.ErrBackupNotFound {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{
				"configured":          false,
				"storage_destination": "local",
				"replica_node_id":     nil,
				"backup_method":       "volume",
				"retention_count":     7,
			})
			return
		}
		response.RespondError(w, http.StatusInternalServerError, "failed to fetch backup config")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(cfg)
}

type upsertConfigRequest struct {
	Volumes            []string `json:"volumes"`
	CronExpression     string   `json:"cron_expression"`
	RetentionCount     int      `json:"retention_count"`
	PauseContainer     bool     `json:"pause_container"`
	BackupMethod       string   `json:"backup_method"`
	StorageDestination string   `json:"storage_destination"`
	ReplicaNodeID      *string  `json:"replica_node_id"`
	PgUser             string   `json:"pg_user"`
	Enabled            bool     `json:"enabled"`
}

func (h *BackupHandler) UpsertConfig(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	nodeID := chi.URLParam(r, "nodeId")
	containerName := chi.URLParam(r, "containerName")

	if ok, err := h.rbacSvc.HasNodePermission(r.Context(), claims.UserID, nodeID, identity.PermBackupsManage); err != nil || !ok {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}

	var req upsertConfigRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if err := validateContainerName(containerName); err != nil {
		writeJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}
	for _, v := range req.Volumes {
		if err := validateBackupVolume(v); err != nil {
			writeJSONError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}

	volsRaw, _ := json.Marshal(req.Volumes)
	cronExpr := strings.TrimSpace(req.CronExpression)
	if cronExpr == "" {
		cronExpr = apps.DefaultBackupCron
	}
	retention := req.RetentionCount
	if retention <= 0 {
		retention = 7
	}

	backupMethod := strings.ToLower(strings.TrimSpace(req.BackupMethod))
	if backupMethod != "pg_dump" && backupMethod != "image" {
		backupMethod = "volume"
	}

	storageDest := strings.ToLower(strings.TrimSpace(req.StorageDestination))
	switch storageDest {
	case "local", "local_and_parent", "local_and_replica", "remote_node":
	default:
		storageDest = "local"
	}

	var replicaNodeID *string
	if req.ReplicaNodeID != nil && strings.TrimSpace(*req.ReplicaNodeID) != "" {
		rid := strings.TrimSpace(*req.ReplicaNodeID)
		if rid == nodeID {
			writeJSONError(w, "replica_node_id cannot be the same as the source node", http.StatusBadRequest)
			return
		}
		if ok, err := h.rbacSvc.HasNodePermission(r.Context(), claims.UserID, rid, identity.PermFilesWrite); err != nil || !ok {
			writeJSONError(w, "forbidden: no write permission on selected replica node", http.StatusForbidden)
			return
		}
		replicaNodeID = &rid
	}

	if (storageDest == "remote_node" || storageDest == "local_and_replica") && replicaNodeID == nil {
		writeJSONError(w, "replica_node_id is required for remote_node or local_and_replica storage", http.StatusBadRequest)
		return
	}

	pgUser := strings.TrimSpace(req.PgUser)
	if pgUser == "" {
		pgUser = "postgres"
	}
	if err := validatePgIdentifier("user", pgUser); err != nil {
		writeJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	cfg, err := h.backupSvc.UpsertConfig(&apps.BackupConfig{
		UserID:             claims.UserID,
		NodeID:             nodeID,
		ContainerName:      containerName,
		Volumes:            volsRaw,
		CronExpression:     cronExpr,
		RetentionCount:     retention,
		PauseContainer:     req.PauseContainer,
		BackupMethod:       backupMethod,
		StorageDestination: storageDest,
		ReplicaNodeID:      replicaNodeID,
		PgUser:             pgUser,
		Enabled:            req.Enabled,
	})
	if errors.Is(err, apps.ErrInvalidBackupSchedule) {
		writeJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		log.Printf("[ERROR] upsert backup config: %v", err)
		writeJSONError(w, "failed to save backup config", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(cfg)
}

// ─── Records Handlers ────────────────────────────────────────────────────────

func (h *BackupHandler) ListRecords(w http.ResponseWriter, r *http.Request) {
	nodeID := chi.URLParam(r, "nodeId")
	containerName := chi.URLParam(r, "containerName")

	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if ok, err := h.rbacSvc.HasNodePermission(r.Context(), claims.UserID, nodeID, identity.PermBackupsRead); err != nil || !ok {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}

	recs, err := h.backupSvc.ListRecordsByContainer(nodeID, containerName)
	if err != nil {
		response.RespondError(w, http.StatusInternalServerError, "failed to fetch backup records")
		return
	}

	h.files.ReconcileRecords(r.Context(), recs)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(recs)
}

func (h *BackupHandler) DeleteRecord(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		writeJSONError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	recordID := chi.URLParam(r, "recordId")
	rec, err := h.backupSvc.GetRecordByID(recordID)
	if err != nil || rec == nil {
		writeJSONError(w, "backup record not found", http.StatusNotFound)
		return
	}

	if h.rbacSvc != nil {
		if ok, err := h.rbacSvc.HasNodePermission(r.Context(), claims.UserID, rec.NodeID, identity.PermBackupsManage); err != nil || !ok {
			writeJSONError(w, "forbidden", http.StatusForbidden)
			return
		}
	} else if rec.UserID != claims.UserID {
		writeJSONError(w, "forbidden", http.StatusForbidden)
		return
	}

	if err := h.files.DeleteBackup(r.Context(), rec, deletedByLabel(claims)); err != nil {
		var partial *apps.PartialDeleteError
		switch {
		case errors.Is(err, apps.ErrBackupStillRunning):
			writeJSONError(w, err.Error(), http.StatusConflict)
		case errors.Is(err, apps.ErrBackupInObjectStorage):
			writeJSONError(w, err.Error(), http.StatusNotImplemented)
		case errors.As(err, &partial):
			writeJSONError(w, partial.Error(), http.StatusFailedDependency)
		default:
			writeJSONError(w, "archive removed but failed to update record", http.StatusInternalServerError)
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "deleted"})
}

func deletedByLabel(c *middleware.Claims) string {
	if c.Email != "" {
		return c.Email
	}
	return c.UserID
}

func writeJSONError(w http.ResponseWriter, msg string, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// ─── Run & Restore Actions ───────────────────────────────────────────────────

func (h *BackupHandler) RunManualBackup(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		writeJSONError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	nodeID := chi.URLParam(r, "nodeId")
	containerName := chi.URLParam(r, "containerName")

	if ok, err := h.rbacSvc.HasNodePermission(r.Context(), claims.UserID, nodeID, identity.PermBackupsCreate); err != nil || !ok {
		writeJSONError(w, "forbidden", http.StatusForbidden)
		return
	}

	rec, err := h.runner.RunManual(claims.UserID, nodeID, containerName, h.agentAPIURL(r))
	if err != nil {
		log.Printf("[ERROR] run backup of %s on node %s: %v", containerName, nodeID, err)
		writeJSONError(w, "could not start backup", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(rec)
}

func (h *BackupHandler) RestoreBackup(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	recordID := chi.URLParam(r, "recordId")
	rec, err := h.backupSvc.GetRecordByID(recordID)
	if err != nil || rec == nil {
		response.RespondError(w, http.StatusNotFound, "backup record not found")
		return
	}

	if ok, err := h.rbacSvc.HasNodePermission(r.Context(), claims.UserID, rec.NodeID, identity.PermBackupsRestore); err != nil || !ok {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}

	restoreRec, jobID, err := h.runner.Restore(claims.UserID, rec, h.agentAPIURL(r))
	if errors.Is(err, apps.ErrBackupConfigMissing) {
		response.RespondError(w, http.StatusBadRequest, "backup configuration missing")
		return
	}
	if err != nil {
		log.Printf("[ERROR] restore backup %s: %v", rec.ID, err)
		writeJSONError(w, "could not start restore", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"status":    "restoring",
		"job_id":    jobID,
		"record_id": restoreRec.ID,
	})
}

// agentAPIURL is the URL the node agent uses to reach this API (archive uploads and downloads).
func (h *BackupHandler) agentAPIURL(r *http.Request) string {
	if h.nodeFileHandler != nil {
		return h.nodeFileHandler.ResolveMasterBaseURL(r)
	}
	if u := platform.AgentAPIURL(nil, requestBaseURL(r)); u != "" {
		return u
	}
	return "http://127.0.0.1:" + platform.AgentAPIPort()
}

// ─── Upload & Download Handlers ─────────────────────────────────────────────

func (h *BackupHandler) UploadReplicatedBackup(w http.ResponseWriter, r *http.Request) {
	nodeToken := middleware.GetNodeToken(r.Context())
	nodeID := chi.URLParam(r, "nodeId")
	recordID := chi.URLParam(r, "recordId")

	if nodeToken == nil || nodeToken.NodeID != nodeID {
		writeJSONError(w, "forbidden: node_id mismatch", http.StatusForbidden)
		return
	}

	rec, err := h.backupSvc.GetRecordByID(recordID)
	if err != nil || rec == nil {
		writeJSONError(w, "backup record not found", http.StatusNotFound)
		return
	}
	if rec.NodeID != nodeID {
		writeJSONError(w, "forbidden: backup record belongs to another node", http.StatusForbidden)
		return
	}
	if err := validateContainerName(rec.ContainerName); err != nil {
		writeJSONError(w, "invalid container name on backup record", http.StatusBadRequest)
		return
	}

	filename := r.URL.Query().Get("filename")
	if filename == "" {
		filename = fmt.Sprintf("%s.tar.gz", recordID)
	}
	filename = filepath.Base(filename)

	// Copies on this server's disk count against the node owner's plan: refuse when the archive does not
	// fit, and stop reading once it passes what is left (uploads may not announce their size).
	if h.nodeSvc != nil {
		if n, err := h.nodeSvc.GetByID(nodeID); err == nil && n != nil && n.OwnerID != nil {
			left, err := planLimits.Remaining(*n.OwnerID, identity.ResourceBackupStorage)
			if err == nil && left != nil && r.ContentLength > *left {
				err = planLimits.Check(*n.OwnerID, identity.ResourceBackupStorage, r.ContentLength)
			}
			if err != nil {
				writeLimitError(w, err, identity.ResourceBackupStorage)
				return
			}
			if left != nil {
				r.Body = http.MaxBytesReader(w, r.Body, *left)
			}
		}
	}

	baseDir := platform.BackupsDir()
	if usage, err := platform.GetStorageUsage(baseDir); err == nil {
		if usage.UsagePercent >= 98.0 {
			log.Printf("[ERROR] parent storage %s is critically full (%.1f%%), rejecting backup upload", baseDir, usage.UsagePercent)
			writeJSONError(w, "parent node storage is full (>= 98% used)", http.StatusInsufficientStorage)
			return
		} else if usage.WarningHigh {
			log.Printf("[WARN] parent storage %s usage is high (%.1f%%)", baseDir, usage.UsagePercent)
		}
	}
	targetDir, targetPath := h.files.ParentArchiveLocation(nodeID, rec.ContainerName, filename)
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		log.Printf("[ERROR] create parent backup dir %s: %v", targetDir, err)
		writeJSONError(w, "failed to create storage directory", http.StatusInternalServerError)
		return
	}

	tmpPath := targetPath + ".part"

	out, err := os.Create(tmpPath)
	if err != nil {
		log.Printf("[ERROR] create temp backup file %s: %v", tmpPath, err)
		writeJSONError(w, "failed to create file", http.StatusInternalServerError)
		return
	}

	n, err := io.Copy(out, r.Body)
	_ = out.Close()
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		_ = os.Remove(tmpPath)
		log.Printf("[WARN] backup upload for record %s passes the owner's backup storage limit", recordID)
		writeJSONError(w, "backup storage limit reached", http.StatusForbidden)
		return
	}
	if err != nil {
		_ = os.Remove(tmpPath)
		log.Printf("[ERROR] stream copy backup: %v", err)
		writeJSONError(w, "failed to write backup stream", http.StatusInternalServerError)
		return
	}

	if err := os.Rename(tmpPath, targetPath); err != nil {
		_ = os.Remove(tmpPath)
		writeJSONError(w, "failed to commit backup file", http.StatusInternalServerError)
		return
	}

	// Record the parent copy, start the replica copy (if configured) and apply retention.
	h.files.AfterParentUpload(rec, targetDir, targetPath, n, h.agentAPIURL(r))

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"status":          "replicated",
		"parent_path":     targetPath,
		"file_size_bytes": n,
	})
}

func (h *BackupHandler) DownloadForNode(w http.ResponseWriter, r *http.Request) {
	nodeToken := middleware.GetNodeToken(r.Context())
	nodeID := chi.URLParam(r, "nodeId")
	recordID := chi.URLParam(r, "recordId")

	if nodeToken == nil || nodeToken.NodeID != nodeID {
		writeJSONError(w, "forbidden: node_id mismatch", http.StatusForbidden)
		return
	}

	rec, err := h.backupSvc.GetRecordByID(recordID)
	if err != nil || rec == nil {
		writeJSONError(w, "backup record not found", http.StatusNotFound)
		return
	}
	// Restores are dispatched to the record's own node; no other node may fetch its archive.
	if rec.NodeID != nodeID {
		writeJSONError(w, "forbidden: backup record belongs to another node", http.StatusForbidden)
		return
	}

	if parentPath := h.files.TrustedParentPath(rec); parentPath != "" {
		if _, err := os.Stat(parentPath); err == nil {
			http.ServeFile(w, r, parentPath)
			return
		}
	}

	if rec.ReplicaNodeID != nil && *rec.ReplicaNodeID != "" && rec.ReplicaPath != nil && *rec.ReplicaPath != "" && h.nodeFileHandler != nil && h.nodeSvc != nil {
		if replicaNode, err := h.nodeSvc.GetByID(*rec.ReplicaNodeID); err == nil && replicaNode != nil {
			if err := h.nodeFileHandler.StreamSharedFileAttachment(w, r, replicaNode, *rec.ReplicaPath, filepath.Base(*rec.ReplicaPath)); err == nil {
				return
			}
		}
	}

	writeJSONError(w, "no replicated backup file available on parent or replica node", http.StatusNotFound)
}

func (h *BackupHandler) DownloadBackup(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		writeJSONError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	recordID := chi.URLParam(r, "recordId")
	rec, err := h.backupSvc.GetRecordByID(recordID)
	if err != nil || rec == nil {
		writeJSONError(w, "backup record not found", http.StatusNotFound)
		return
	}

	if h.rbacSvc != nil {
		// backups:create, not backups:read: the archive holds all of the container's data (databases,
		// secrets), and viewers have backups:read.
		if ok, err := h.rbacSvc.HasNodePermission(r.Context(), claims.UserID, rec.NodeID, identity.PermBackupsCreate); err != nil || !ok {
			writeJSONError(w, "forbidden", http.StatusForbidden)
			return
		}
	} else if rec.UserID != claims.UserID {
		writeJSONError(w, "forbidden", http.StatusForbidden)
		return
	}

	// 1. If stored on parent node disk, serve directly
	if parentPath := h.files.TrustedParentPath(rec); parentPath != "" {
		if _, err := os.Stat(parentPath); err == nil {
			filename := filepath.Base(parentPath)
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
			http.ServeFile(w, r, parentPath)
			return
		}
	}

	// 2. If stored on the source node's shared directory, stream via gRPC/HTTP
	if rec.LocalPath != nil && *rec.LocalPath != "" && h.nodeFileHandler != nil && h.nodeSvc != nil {
		if srcNode, err := h.nodeSvc.GetByID(rec.NodeID); err == nil && srcNode != nil {
			relPath := apps.SharedBackupRelPath(*rec.LocalPath, rec.ContainerName)
			filename := filepath.Base(*rec.LocalPath)
			if err := h.nodeFileHandler.StreamSharedFileAttachment(w, r, srcNode, relPath, filename); err == nil {
				return
			} else {
				log.Printf("[WARN] stream backup from source node %s (%s) failed: %v", rec.NodeID, relPath, err)
			}
		}
	}

	// 3. If replicated to another node's shared directory, stream from replica node
	if rec.ReplicaNodeID != nil && *rec.ReplicaNodeID != "" && rec.ReplicaPath != nil && *rec.ReplicaPath != "" && h.nodeFileHandler != nil && h.nodeSvc != nil {
		if replicaNode, err := h.nodeSvc.GetByID(*rec.ReplicaNodeID); err == nil && replicaNode != nil {
			filename := filepath.Base(*rec.ReplicaPath)
			if err := h.nodeFileHandler.StreamSharedFileAttachment(w, r, replicaNode, *rec.ReplicaPath, filename); err == nil {
				return
			} else {
				log.Printf("[WARN] stream backup from replica node %s (%s) failed: %v", *rec.ReplicaNodeID, *rec.ReplicaPath, err)
			}
		}
	}

	writeJSONError(w, "backup file is not available on parent, source, or replica node", http.StatusNotFound)
}

// GetStorageUsage reports the disk usage of the API host's backup storage. It describes the platform's
// own server, not a node, so only admins can see it.
func (h *BackupHandler) GetStorageUsage(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || !checkAdminAccess(r.Context(), h.rbacSvc, claims.UserID) {
		writeJSONError(w, "forbidden: admin only", http.StatusForbidden)
		return
	}
	usage, err := platform.GetStorageUsage(platform.BackupsDir())
	if err != nil {
		writeJSONError(w, "could not inspect storage usage", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(usage)
}

func strPtr(s string) *string {
	return &s
}

// nodePerm returns the route-level node authorization middleware (see requireNodePerm).
func (h *BackupHandler) nodePerm(perm string) func(http.Handler) http.Handler {
	return requireNodePerm(func() *identity.RBACService { return h.rbacSvc }, perm)
}
