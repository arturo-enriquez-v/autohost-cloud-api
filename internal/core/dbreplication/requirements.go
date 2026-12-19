// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package dbreplication

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"regexp"
	"strings"
)

// inspectResult is db.inspect's output (autohost-agent internal/dispatcher/db_replication_commands.go).
type inspectResult struct {
	Running            bool     `json:"running"`
	Image              string   `json:"image"`
	RepoDigests        []string `json:"repo_digests"`
	Arch               string   `json:"arch"`
	ServerArgs         []string `json:"server_args"`
	PGData             string   `json:"pgdata"`
	DataMount          string   `json:"data_mount"`
	AdminUser          string   `json:"admin_user"`
	Superuser          bool     `json:"superuser"`
	VersionNum         int64    `json:"version_num"`
	Version            string   `json:"version"`
	InRecovery         bool     `json:"in_recovery"`
	WalLevel           string   `json:"wal_level"`
	MaxWalSenders      int64    `json:"max_wal_senders"`
	MaxReplicationSlot int64    `json:"max_replication_slots"`
	SyncStandbyNames   string   `json:"synchronous_standby_names"`
	DatabaseSizeBytes  int64    `json:"database_size_bytes"`
	OtherMounts        []string `json:"other_mounts"`
	PublishedPorts     []struct {
		HostIP   string `json:"host_ip"`
		HostPort string `json:"host_port"`
	} `json:"published_ports"`
	Networks []string `json:"networks"`
}

// switchBlocker says why a group's replica, as db.inspect describes it, cannot take the primary's place,
// or "" if it can. Its node must reach it over the VPN: it publishes port 5432 there, or a relay can join
// it on a user-defined network (the agent puts the replicas it creates on one).
func switchBlocker(in *inspectResult, vpnIP string) string {
	if !in.Running || !in.InRecovery {
		return "the replica is not running as a replica"
	}
	for _, p := range in.PublishedPorts {
		if p.HostIP == "" || p.HostIP == "0.0.0.0" || p.HostIP == "::" || p.HostIP == vpnIP {
			return ""
		}
	}
	for _, n := range in.Networks {
		if n != "bridge" && n != "host" && n != "none" {
			return ""
		}
	}
	return "the replica neither publishes its port on the VPN nor is on a user-defined network, so no relay can reach it"
}

// checkResult is db.replica.check's output.
type checkResult struct {
	Arch            string `json:"arch"`
	FreeBytes       int64  `json:"free_bytes"`
	ContainerExists bool   `json:"container_exists"`
	VolumeExists    bool   `json:"volume_exists"`
}

// minPGVersion is PostgreSQL 13: max_slot_wal_keep_size.
const minPGVersion = 130000

// freeSpaceMargin is room left on the replica's node besides the copy.
const freeSpaceMargin = 1 << 30

var (
	safeImageRef = regexp.MustCompile(`^[a-z0-9][a-z0-9._/:-]{0,254}@sha256:[a-f0-9]{64}$`)
	safePath     = regexp.MustCompile(`^/[A-Za-z0-9._/-]{1,255}$`)
	safePGUser   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)
	// safeVersion is server_version as distributions build it, e.g. "16.16 (Debian 16.16-1.pgdg13+1)".
	safeVersion    = regexp.MustCompile(`^[0-9A-Za-z .,()+~_:-]{1,64}$`)
	leadingVersion = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*`)
)

// unmetRequirements lists, in words for the user, why the primary cannot be replicated to the node.
func unmetRequirements(in *inspectResult, chk *checkResult, mode Mode, slot string) []string {
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	switch {
	case !in.Running:
		add("the container is not running")
		return out
	case in.InRecovery:
		add("the container is a replica itself")
	}
	if !in.Superuser {
		add("the container's admin user is not a superuser")
	}
	if in.VersionNum < minPGVersion {
		add("PostgreSQL 13 or later is needed")
	}
	if in.WalLevel != "replica" && in.WalLevel != "logical" {
		add("wal_level must be replica (changing it needs a restart of the database)")
	}
	if in.MaxWalSenders < 1 || in.MaxReplicationSlot < 1 {
		add("max_wal_senders and max_replication_slots must be at least 1 (changing them needs a restart)")
	}
	if mode == ModeSync && in.SyncStandbyNames != "" && in.SyncStandbyNames != slot {
		add("the database already waits for another synchronous replica")
	}
	if imageRef(in) == "" {
		add("the image has no registry digest (built locally?): the replica node could not pull it")
	}
	if !safePath.MatchString(in.PGData) || !safePath.MatchString(in.DataMount) {
		add("the data directory is not on a volume or bind mount")
	}
	if !safePGUser.MatchString(in.AdminUser) {
		add("the container's admin user is not supported")
	}
	if in.Arch != chk.Arch {
		add("the image is %s and the replica node is %s", archName(in.Arch), archName(chk.Arch))
	}
	if chk.ContainerExists {
		add("the replica node already has a container with the replica's name")
	}
	if chk.VolumeExists {
		add("the replica node already has this group's volume")
	}
	if need := in.DatabaseSizeBytes + freeSpaceMargin; chk.FreeBytes > 0 && chk.FreeBytes < need {
		add("the replica node has %s free and needs %s", humanBytes(chk.FreeBytes), humanBytes(need))
	}
	return out
}

// imageRef is the primary's image pinned by digest, for the replica to pull the same one.
func imageRef(in *inspectResult) string {
	for _, d := range in.RepoDigests {
		if safeImageRef.MatchString(d) {
			return d
		}
	}
	return ""
}

// replicaWarnings lists what the replica does not carry.
func replicaWarnings(in *inspectResult) []string {
	var w []string
	for _, m := range in.OtherMounts {
		if safePath.MatchString(m) {
			w = append(w, fmt.Sprintf("%s is mounted from outside the data directory: it is not copied to the replica", m))
		}
	}
	return w
}

func archName(a string) string {
	if a == "" {
		return "unknown"
	}
	return a
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// newPassword returns a random password for the replicator, made of letters and digits only so it needs
// no quoting in a connection string.
func newPassword() (string, error) {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 40)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	var sb strings.Builder
	for _, c := range b {
		sb.WriteByte(alphabet[int(c)%len(alphabet)])
	}
	return sb.String(), nil
}

// scramVerifier is what PostgreSQL stores for a SCRAM-SHA-256 password (RFC 7677). The primary only gets
// this, so the password never reaches it.
func scramVerifier(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	const iterations = 4096
	salted, err := pbkdf2.Key(sha256.New, password, salt, iterations, sha256.Size)
	if err != nil {
		return "", err
	}
	mac := func(key []byte, msg string) []byte {
		h := hmac.New(sha256.New, key)
		h.Write([]byte(msg))
		return h.Sum(nil)
	}
	stored := sha256.Sum256(mac(salted, "Client Key"))
	b64 := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s", iterations, b64(salt), b64(stored[:]), b64(mac(salted, "Server Key"))), nil
}

// displayVersion is the server_version db.inspect reported, kept for the user to read: as is when it looks
// like a version, else its leading number.
func displayVersion(v string) string {
	if safeVersion.MatchString(v) {
		return v
	}
	return leadingVersion.FindString(v)
}
