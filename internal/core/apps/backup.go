// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package apps

import (
	"encoding/json"
	"errors"
	"strings"
	"time"
)

var (
	ErrBackupNotFound = errors.New("backup entity not found")
	ErrNotFound       = ErrBackupNotFound
)

type StorageCredential struct {
	ID              string    `db:"id"                json:"id"`
	UserID          string    `db:"user_id"           json:"user_id"`
	Name            string    `db:"name"              json:"name"`
	Provider        string    `db:"provider"          json:"provider"`
	Endpoint        string    `db:"endpoint"          json:"endpoint"`
	Bucket          string    `db:"bucket"            json:"bucket"`
	Region          string    `db:"region"            json:"region"`
	AccessKeyID     string    `db:"access_key_id"     json:"access_key_id"`
	SecretAccessKey string    `db:"secret_access_key" json:"secret_access_key,omitempty"`
	IsDefault       bool      `db:"is_default"        json:"is_default"`
	CreatedAt       time.Time `db:"created_at"        json:"created_at"`
	UpdatedAt       time.Time `db:"updated_at"        json:"updated_at"`
}

type BackupConfig struct {
	ID                  string          `db:"id"                    json:"id"`
	UserID              string          `db:"user_id"               json:"user_id"`
	NodeID              string          `db:"node_id"               json:"node_id"`
	ProjectID           *string         `db:"project_id"            json:"project_id,omitempty"`
	ContainerName       string          `db:"container_name"        json:"container_name"`
	Volumes             json.RawMessage `db:"volumes"               json:"volumes"`
	CronExpression      string          `db:"cron_expression"       json:"cron_expression"`
	RetentionCount      int             `db:"retention_count"       json:"retention_count"`
	PauseContainer      bool            `db:"pause_container"       json:"pause_container"`
	BackupMethod        string          `db:"backup_method"         json:"backup_method"`
	StorageDestination  string          `db:"storage_destination"  json:"storage_destination"`
	ReplicaNodeID       *string         `db:"replica_node_id"      json:"replica_node_id,omitempty"`
	PgUser              string          `db:"pg_user"               json:"pg_user"`
	StorageCredentialID *string         `db:"storage_credential_id" json:"storage_credential_id,omitempty"`
	Enabled             bool            `db:"enabled"               json:"enabled"`
	// NextRunAt is when the scheduler runs it next (nil while disabled); LastRunAt when it last did.
	NextRunAt *time.Time `db:"next_run_at"           json:"next_run_at,omitempty"`
	LastRunAt *time.Time `db:"last_run_at"           json:"last_run_at,omitempty"`
	CreatedAt time.Time  `db:"created_at"            json:"created_at"`
	UpdatedAt time.Time  `db:"updated_at"            json:"updated_at"`
}

type BackupRecord struct {
	ID                 string     `db:"id"                  json:"id"`
	BackupConfigID     string     `db:"backup_config_id"    json:"backup_config_id"`
	NodeID             string     `db:"node_id"             json:"node_id"`
	UserID             string     `db:"user_id"             json:"user_id"`
	JobID              *string    `db:"job_id"              json:"job_id,omitempty"`
	ContainerName      string     `db:"container_name"      json:"container_name"`
	StorageDestination string     `db:"storage_destination" json:"storage_destination"`
	LocalPath          *string    `db:"local_path"          json:"local_path,omitempty"`
	ParentPath         *string    `db:"parent_path"         json:"parent_path,omitempty"`
	ReplicaNodeID      *string    `db:"replica_node_id"     json:"replica_node_id,omitempty"`
	ReplicaPath        *string    `db:"replica_path"        json:"replica_path,omitempty"`
	S3Key              *string    `db:"s3_key"              json:"s3_key,omitempty"`
	FileSizeBytes      int64      `db:"file_size_bytes"     json:"file_size_bytes"`
	BackupMethod       string     `db:"backup_method"       json:"backup_method"`
	TriggerType        string     `db:"trigger_type"        json:"trigger_type"`
	Status             string     `db:"status"              json:"status"`
	ErrorMessage       *string    `db:"error_message"       json:"error_message,omitempty"`
	UserEmail          *string    `db:"user_email"          json:"user_email,omitempty"`
	StartedAt          time.Time  `db:"started_at"          json:"started_at"`
	CompletedAt        *time.Time `db:"completed_at"        json:"completed_at,omitempty"`
}

type BackupRepository interface {
	// Storage Credentials
	CreateCredential(cred *StorageCredential) (*StorageCredential, error)
	GetCredentialByID(id, userID string) (*StorageCredential, error)
	ListCredentialsByUser(userID string) ([]*StorageCredential, error)
	DeleteCredential(id, userID string) error

	// Backup Configs
	UpsertConfig(cfg *BackupConfig) (*BackupConfig, error)
	GetConfigByContainer(nodeID, containerName string) (*BackupConfig, error)
	GetConfigByID(id string) (*BackupConfig, error)
	// ListDueConfigs returns the enabled configurations whose next_run_at is unset or not after now.
	ListDueConfigs(now time.Time) ([]*BackupConfig, error)
	// ClaimConfigRun moves next_run_at from prev to next (and sets last_run_at when ranAt is not nil) only if
	// the configuration is still enabled and next_run_at is still prev. It reports whether it did: with
	// several API instances, only one of them runs each scheduled backup.
	ClaimConfigRun(id string, prev *time.Time, next time.Time, ranAt *time.Time) (bool, error)
	// DisableConfig turns off the schedule of a configuration.
	DisableConfig(id string) error
	// HasRunningRecord reports whether the configuration has a backup still running that started after since.
	HasRunningRecord(configID string, since time.Time) (bool, error)
	// FailStaleRecords marks as failed, with errMsg, the records still running that started before
	// startedBefore, and returns them.
	FailStaleRecords(startedBefore time.Time, errMsg string) ([]*BackupRecord, error)

	// Backup Records
	CreateRecord(rec *BackupRecord) (*BackupRecord, error)
	UpdateRecordStatus(id string, status string, s3Key, localPath, parentPath string, fileSize int64, errMsg *string) error
	UpdateRecordByJobID(jobID string, status string, s3Key, localPath, parentPath string, fileSize int64, errMsg *string) error
	UpdateRecordParentPath(id string, parentPath string, fileSize int64) error
	UpdateRecordReplica(id string, replicaNodeID string, replicaPath string) error
	ClearRecordLocalPath(id string) error
	UpdateRecordLocations(id string, localPath, parentPath, replicaPath *string) error
	MarkRecordDeleted(id string, reason string) error
	UpdateRecordJobID(id string, jobID string) error
	ListRecordsByContainer(nodeID, containerName string) ([]*BackupRecord, error)
	GetRecordByID(id string) (*BackupRecord, error)
	GetRecordByJobID(jobID string) (*BackupRecord, error)
}

// BackupFailureNotifier is told when a scheduled backup fails (implemented by internal/alerting). Manual
// backups are not reported: whoever started one sees the result.
type BackupFailureNotifier interface {
	BackupFailed(rec *BackupRecord)
}

// errStaleBackup is stored on a record the agent never reported a result for.
const errStaleBackup = "the node did not report the result of the backup"

type BackupService struct {
	repo           BackupRepository
	onJobCompleted func(jobID string)
	notifier       BackupFailureNotifier
}

func NewBackupService(repo BackupRepository) *BackupService {
	return &BackupService{repo: repo}
}

func (s *BackupService) SetOnJobCompleted(fn func(jobID string)) {
	s.onJobCompleted = fn
}

// SetFailureNotifier sets who is told about failed scheduled backups.
func (s *BackupService) SetFailureNotifier(n BackupFailureNotifier) {
	s.notifier = n
}

// notifyFailed reports a failed scheduled backup, in the background (it may send emails and messages).
func (s *BackupService) notifyFailed(rec *BackupRecord) {
	if s.notifier == nil || rec == nil || rec.TriggerType != TriggerScheduled {
		return
	}
	go s.notifier.BackupFailed(rec)
}

// FailStaleRecords marks as failed the backups and restores still running after maxAge (the agent never
// reported) and reports the scheduled ones. It returns how many it marked.
func (s *BackupService) FailStaleRecords(now time.Time, maxAge time.Duration) (int, error) {
	recs, err := s.repo.FailStaleRecords(now.Add(-maxAge), errStaleBackup)
	if err != nil {
		return 0, err
	}
	for _, rec := range recs {
		s.notifyFailed(rec)
	}
	return len(recs), nil
}

func (s *BackupService) CreateCredential(cred *StorageCredential) (*StorageCredential, error) {
	return s.repo.CreateCredential(cred)
}

func (s *BackupService) ListCredentials(userID string) ([]*StorageCredential, error) {
	return s.repo.ListCredentialsByUser(userID)
}

func (s *BackupService) DeleteCredential(id, userID string) error {
	return s.repo.DeleteCredential(id, userID)
}

func (s *BackupService) GetCredentialByID(id, userID string) (*StorageCredential, error) {
	return s.repo.GetCredentialByID(id, userID)
}

// UpsertConfig validates the schedule and stores the configuration. An enabled one gets its next run time;
// a disabled one has none.
func (s *BackupService) UpsertConfig(cfg *BackupConfig) (*BackupConfig, error) {
	if strings.TrimSpace(cfg.CronExpression) == "" {
		cfg.CronExpression = DefaultBackupCron
	}
	next, err := NextBackupRun(cfg.CronExpression, time.Now())
	if err != nil {
		return nil, err
	}
	cfg.NextRunAt = nil
	if cfg.Enabled {
		cfg.NextRunAt = &next
	}
	return s.repo.UpsertConfig(cfg)
}

func (s *BackupService) ListDueConfigs(now time.Time) ([]*BackupConfig, error) {
	return s.repo.ListDueConfigs(now)
}

func (s *BackupService) ClaimConfigRun(id string, prev *time.Time, next time.Time, ranAt *time.Time) (bool, error) {
	return s.repo.ClaimConfigRun(id, prev, next, ranAt)
}

func (s *BackupService) DisableConfig(id string) error {
	return s.repo.DisableConfig(id)
}

func (s *BackupService) HasRunningRecord(configID string, since time.Time) (bool, error) {
	return s.repo.HasRunningRecord(configID, since)
}

func (s *BackupService) GetConfigByContainer(nodeID, containerName string) (*BackupConfig, error) {
	return s.repo.GetConfigByContainer(nodeID, containerName)
}

func (s *BackupService) GetConfigByID(id string) (*BackupConfig, error) {
	return s.repo.GetConfigByID(id)
}

func (s *BackupService) CreateRecord(rec *BackupRecord) (*BackupRecord, error) {
	return s.repo.CreateRecord(rec)
}

func (s *BackupService) UpdateRecordStatus(id string, status string, s3Key, localPath, parentPath string, fileSize int64, errMsg *string) error {
	return s.repo.UpdateRecordStatus(id, status, s3Key, localPath, parentPath, fileSize, errMsg)
}

func (s *BackupService) UpdateRecordByJobID(jobID string, status string, s3Key, localPath, parentPath string, fileSize int64, errMsg *string) error {
	// A failure is reported once, when the record goes from running to failed (not again if the agent
	// reports after the record was already marked as stale).
	var before *BackupRecord
	if status == "failed" && s.notifier != nil {
		before, _ = s.repo.GetRecordByJobID(jobID)
	}
	err := s.repo.UpdateRecordByJobID(jobID, status, s3Key, localPath, parentPath, fileSize, errMsg)
	if err == nil && status == "completed" && s.onJobCompleted != nil {
		go s.onJobCompleted(jobID)
	}
	if err == nil && before != nil && before.Status == "running" {
		rec := *before
		rec.Status, rec.ErrorMessage = "failed", errMsg
		s.notifyFailed(&rec)
	}
	return err
}

func (s *BackupService) UpdateRecordParentPath(id string, parentPath string, fileSize int64) error {
	return s.repo.UpdateRecordParentPath(id, parentPath, fileSize)
}

func (s *BackupService) UpdateRecordReplica(id string, replicaNodeID string, replicaPath string) error {
	return s.repo.UpdateRecordReplica(id, replicaNodeID, replicaPath)
}

func (s *BackupService) ClearRecordLocalPath(id string) error {
	return s.repo.ClearRecordLocalPath(id)
}

// UpdateRecordLocations overwrites the three storage location columns (nil clears a column).
func (s *BackupService) UpdateRecordLocations(id string, localPath, parentPath, replicaPath *string) error {
	return s.repo.UpdateRecordLocations(id, localPath, parentPath, replicaPath)
}

// MarkRecordDeleted flags a backup whose archive no longer exists on any storage location.
// The row is kept so it still shows up in the activity/audit log.
func (s *BackupService) MarkRecordDeleted(id string, reason string) error {
	return s.repo.MarkRecordDeleted(id, reason)
}

func (s *BackupService) GetRecordByJobID(jobID string) (*BackupRecord, error) {
	return s.repo.GetRecordByJobID(jobID)
}

func (s *BackupService) UpdateRecordJobID(id string, jobID string) error {
	return s.repo.UpdateRecordJobID(id, jobID)
}

func (s *BackupService) ListRecordsByContainer(nodeID, containerName string) ([]*BackupRecord, error) {
	return s.repo.ListRecordsByContainer(nodeID, containerName)
}

func (s *BackupService) GetRecordByID(id string) (*BackupRecord, error) {
	return s.repo.GetRecordByID(id)
}
