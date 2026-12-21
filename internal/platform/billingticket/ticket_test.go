// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package billingticket

import (
	"errors"
	"strings"
	"testing"
	"time"
)

const secret = "0123456789abcdef0123456789abcdef"

func TestTicketRoundTrip(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tk, err := Sign(secret, Claims{UserID: "u1", Email: "a@b.c", Action: ActionCheckout, Target: "pro"}, now)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Verify(secret, tk, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if c.UserID != "u1" || c.Target != "pro" || c.Version != Version || len(c.ID) != 32 || c.ExpiresAt != now.Add(TTL).Unix() {
		t.Fatalf("claims = %+v", c)
	}
	other, _ := Sign(secret, Claims{UserID: "u1"}, now)
	if other == tk {
		t.Fatal("two tickets must differ")
	}
}

func TestTicketRejects(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tk, _ := Sign(secret, Claims{UserID: "u1", Action: ActionPortal}, now)
	payload, sig, _ := strings.Cut(tk, ".")
	forged, _ := Sign(secret, Claims{UserID: "u2", Action: ActionPortal}, now)
	forgedPayload, _, _ := strings.Cut(forged, ".")

	cases := map[string]struct {
		secret, ticket string
		at             time.Time
		want           error
	}{
		"other secret":    {strings.Repeat("x", 32), tk, now, ErrSignature},
		"swapped payload": {secret, forgedPayload + "." + sig, now, ErrSignature},
		"no signature":    {secret, payload, now, ErrMalformed},
		"expired":         {secret, tk, now.Add(TTL), ErrExpired},
		"empty":           {secret, "", now, ErrMalformed},
	}
	for name, tc := range cases {
		if _, err := Verify(tc.secret, tc.ticket, tc.at); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
	}
}

// fixedTicket follows the format in the package comment, computed with openssl. The billing service's
// tests check the same ticket, so the two sides cannot drift apart.
const fixedTicket = "eyJ2IjoxLCJqdGkiOiJ0LTEiLCJzdWIiOiJ1MSIsImVtYWlsIjoiYUBiLmMiLCJhY3QiOiJjaGVja291dCIsInRhcmdldCI6InBybyIsImlhdCI6MTgwMDAwMDAwMCwiZXhwIjoxODAwMDAwMzAwfQ.zX7Nifi6qno7tGyyFCRY5WqB7txWQJhcNM0gdVXAeUQ"

func TestTicketMatchesTheFormat(t *testing.T) {
	c, err := Verify(secret, fixedTicket, time.Unix(1_800_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if c.ID != "t-1" || c.UserID != "u1" || c.Action != ActionCheckout || c.Target != "pro" {
		t.Fatalf("claims = %+v", c)
	}
}
