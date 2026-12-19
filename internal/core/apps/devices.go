// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package apps

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
)

// ErrInvalidDevice is returned when a requested device mapping is not allowed.
var ErrInvalidDevice = errors.New("invalid device")

// MaxDevices bounds the device mappings of one install.
const MaxDevices = 8

// allowedDevicePrefixes mirrors the agent's compose validator (allowedHardwareDevicePrefixes): GPUs for
// transcoding, cameras, USB serial dongles, TUN and audio. The agent checks again before installing.
var allowedDevicePrefixes = []string{
	"/dev/dri",
	"/dev/vchiq",
	"/dev/vcsm",
	"/dev/video",
	"/dev/ttyUSB",
	"/dev/ttyACM",
	"/dev/serial/",
	"/dev/net/tun",
	"/dev/snd",
	"/dev/bus/usb/",
}

// devicePathRe is an absolute /dev path without odd characters.
var devicePathRe = regexp.MustCompile(`^/dev/[A-Za-z0-9_./-]+$`)

// ValidateDevices checks compose `devices` entries (`host[:container[:perms]]`) before they are sent to
// the agent, so a mapping the agent would refuse fails the request instead of the install.
func ValidateDevices(devices []string) error {
	if len(devices) > MaxDevices {
		return fmt.Errorf("%w: at most %d devices", ErrInvalidDevice, MaxDevices)
	}
	for _, d := range devices {
		parts := strings.Split(d, ":")
		if len(parts) > 3 {
			return fmt.Errorf("%w: %q is not host[:container[:permissions]]", ErrInvalidDevice, d)
		}
		for _, p := range parts[:min(len(parts), 2)] {
			if !devicePathRe.MatchString(p) || strings.Contains(p, "..") || path.Clean(p) != p {
				return fmt.Errorf("%w: %q is not a /dev path", ErrInvalidDevice, d)
			}
		}
		if len(parts) == 3 && (parts[2] == "" || strings.Trim(parts[2], "rwm") != "") {
			return fmt.Errorf("%w: permissions of %q must be a combination of r, w and m", ErrInvalidDevice, d)
		}
		if !hasAllowedDevicePrefix(parts[0]) {
			return fmt.Errorf("%w: %s is not an allowed device (GPU, camera, USB serial, TUN or audio)", ErrInvalidDevice, parts[0])
		}
	}
	return nil
}

func hasAllowedDevicePrefix(dev string) bool {
	for _, prefix := range allowedDevicePrefixes {
		if strings.HasPrefix(dev, prefix) {
			return true
		}
	}
	return false
}
