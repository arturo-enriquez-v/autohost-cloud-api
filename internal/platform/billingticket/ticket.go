// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

// Package billingticket signs the short-lived tickets that send a signed-in user to the billing service
// (a separate program that handles subscriptions on a hosted server). The billing service checks them
// with the same BILLING_SERVICE_TOKEN, so it learns who the user is without ever seeing their session.
//
// A ticket is base64url(JSON claims) "." base64url(HMAC-SHA256(key, first part)), without padding, where
// key = HMAC-SHA256(BILLING_SERVICE_TOKEN, "autohost-billing-ticket"). The billing service must also
// refuse an expired ticket and a ticket ID it has already seen.
package billingticket

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Version is the claims format.
const Version = 1

// TTL is how long a ticket is valid.
const TTL = 5 * time.Minute

// Actions the user asks the billing service for.
const (
	ActionCheckout = "checkout" // buy a plan (Target)
	ActionPortal   = "portal"   // manage the subscription: payment method, invoices, cancel
)

var (
	ErrMalformed = errors.New("malformed ticket")
	ErrSignature = errors.New("invalid ticket signature")
	ErrExpired   = errors.New("expired ticket")
)

// Claims are what the ticket says about the user and what they want.
type Claims struct {
	Version   int    `json:"v"`
	ID        string `json:"jti"`
	UserID    string `json:"sub"`
	Email     string `json:"email"`
	Name      string `json:"name,omitempty"`
	PlanID    string `json:"plan,omitempty"` // the user's current plan
	Action    string `json:"act"`
	Target    string `json:"target,omitempty"` // the plan to buy, for checkout
	IssuedAt  int64  `json:"iat"`
	ExpiresAt int64  `json:"exp"`
}

func key(secret string) []byte {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte("autohost-billing-ticket"))
	return m.Sum(nil)
}

func sign(secret, payload string) string {
	m := hmac.New(sha256.New, key(secret))
	m.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// Sign fills in the version, ID and times of c and returns the ticket.
func Sign(secret string, c Claims, now time.Time) (string, error) {
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return "", err
	}
	c.Version = Version
	c.ID = hex.EncodeToString(id)
	c.IssuedAt = now.Unix()
	c.ExpiresAt = now.Add(TTL).Unix()
	raw, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	return payload + "." + sign(secret, payload), nil
}

// Verify checks the signature and expiry of a ticket and returns its claims. It does not know which
// tickets were already used: that is up to the caller.
func Verify(secret, ticket string, now time.Time) (*Claims, error) {
	payload, sig, ok := strings.Cut(ticket, ".")
	if !ok || payload == "" || sig == "" {
		return nil, ErrMalformed
	}
	if !hmac.Equal([]byte(sig), []byte(sign(secret, payload))) {
		return nil, ErrSignature
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return nil, ErrMalformed
	}
	var c Claims
	if err := json.Unmarshal(raw, &c); err != nil || c.Version != Version || c.ID == "" || c.UserID == "" {
		return nil, ErrMalformed
	}
	if now.Unix() >= c.ExpiresAt {
		return nil, ErrExpired
	}
	return &c, nil
}
