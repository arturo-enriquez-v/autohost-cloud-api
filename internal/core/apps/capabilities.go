// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package apps

import (
	"errors"
	"fmt"
	"strings"
)

// ErrInvalidCapability is returned when a requested Linux capability is not allowed.
var ErrInvalidCapability = errors.New("invalid capability")

// allowedCapabilities mirrors the agent's compose validator (allowedCapabilities in
// internal/adapters/docker/compose_validator.go): networking and VPNs, ping, file ownership, process
// priority and locked memory. The agent checks again before installing; change both together.
var allowedCapabilities = map[string]bool{
	"NET_ADMIN":        true,
	"NET_RAW":          true,
	"NET_BIND_SERVICE": true,
	"NET_BROADCAST":    true,
	"CHOWN":            true,
	"FOWNER":           true,
	"FSETID":           true,
	"SETUID":           true,
	"SETGID":           true,
	"KILL":             true,
	"SYS_NICE":         true,
	"SYS_RESOURCE":     true,
	"IPC_LOCK":         true,
}

// ValidateCapabilities checks compose `cap_add` entries (with or without the CAP_ prefix) before they are
// sent to the agent, so a capability the agent would refuse fails the request instead of the install.
func ValidateCapabilities(caps []string) error {
	if len(caps) > len(allowedCapabilities) {
		return fmt.Errorf("%w: too many capabilities", ErrInvalidCapability)
	}
	for _, c := range caps {
		if !allowedCapabilities[strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(c)), "CAP_")] {
			return fmt.Errorf("%w: %q is not allowed (allowed: networking, file ownership, process priority and locked memory capabilities)", ErrInvalidCapability, c)
		}
	}
	return nil
}
