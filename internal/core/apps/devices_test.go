// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package apps

import (
	"errors"
	"testing"
)

func TestValidateDevices(t *testing.T) {
	for _, ok := range [][]string{
		nil,
		{"/dev/dri"},
		{"/dev/dri:/dev/dri"},
		{"/dev/dri/renderD128:/dev/dri/renderD128:rwm"},
		{"/dev/ttyUSB0:/dev/ttyUSB0", "/dev/bus/usb/001/002"},
	} {
		if err := ValidateDevices(ok); err != nil {
			t.Errorf("%v: unexpected error %v", ok, err)
		}
	}
	for _, bad := range [][]string{
		{"/dev/sda"},
		{"/dev/mem:/dev/mem"},
		{"/dev/dri/../sda"},
		{"/dev/dri:/dev/dri:rx"},
		{"/dev/dri:/dev/dri:"},
		{"/dev/dri:/dev/dri:r:w"},
		{"/dev/dri:relative"},
		{"dri"},
		{"/dev/dri\n"},
		make([]string, MaxDevices+1),
	} {
		if err := ValidateDevices(bad); !errors.Is(err, ErrInvalidDevice) {
			t.Errorf("%q: err = %v, want ErrInvalidDevice", bad, err)
		}
	}
}

func TestResolveEnvServiceName(t *testing.T) {
	entry, _ := GetCatalogEntry("postgres")
	for _, name := range []string{"db", "my-db_2.prod"} {
		if _, err := entry.ResolveEnv(map[string]string{ServiceNameKey: name, "postgres-password": "pw"}); err != nil {
			t.Errorf("%q: unexpected error %v", name, err)
		}
	}
	for _, name := range []string{"db: x", "-db", "my db", "db#1", "a/b"} {
		if _, err := entry.ResolveEnv(map[string]string{ServiceNameKey: name, "postgres-password": "pw"}); !errors.Is(err, ErrInvalidAppSetting) {
			t.Errorf("%q: err = %v, want ErrInvalidAppSetting", name, err)
		}
	}
}
