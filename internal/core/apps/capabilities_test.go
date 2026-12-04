// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package apps

import (
	"errors"
	"testing"
)

func TestValidateCapabilities(t *testing.T) {
	if err := ValidateCapabilities([]string{"NET_ADMIN", "cap_net_raw", " SYS_NICE "}); err != nil {
		t.Fatalf("unexpected error %v", err)
	}
	for _, bad := range []string{"SYS_ADMIN", "CAP_SYS_PTRACE", "BPF", "ALL", ""} {
		if err := ValidateCapabilities([]string{bad}); !errors.Is(err, ErrInvalidCapability) {
			t.Errorf("%q: err = %v, want ErrInvalidCapability", bad, err)
		}
	}
}
