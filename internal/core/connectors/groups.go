// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package connectors

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

// maxGroupsPerOwner bounds the groups of a user.
const maxGroupsPerOwner = 200

// GroupDefinition is the part of a group a user edits.
type GroupDefinition struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// BaseURL is where the group's methods are sent ("https://api.example.com/v1"); their URLs are paths
	// relative to it. Empty: the methods keep full URLs and the group cannot hold credentials.
	BaseURL string `json:"base_url"`
	// Headers are sent by every method, before the method's own (a method header with the same name
	// wins). Values may use {{vars.NAME}}, not params.
	Headers []KeyValue `json:"headers"`
	// Auth is used by every method when the group has a base URL; its secret only goes to that origin.
	Auth Auth `json:"auth"`
}

// Group is a set of methods (connectors) of the same external API.
type Group struct {
	ID      string `json:"id"`
	OwnerID string `json:"owner_id"`
	GroupDefinition
	HasSecret        bool      `json:"has_secret"`
	SecretCiphertext string    `json:"-"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// GroupInput is a group as sent by the panel. Secret: nil keeps the stored one, "" clears it, any other
// value replaces it.
type GroupInput struct {
	GroupDefinition
	Secret *string `json:"secret,omitempty"`
}

// GroupRepository persists groups. Deleting a group deletes its methods.
type GroupRepository interface {
	ListGroups(ctx context.Context, ownerID string) ([]*Group, error)
	ListAllGroups(ctx context.Context) ([]*Group, error)
	GetGroup(ctx context.Context, id string) (*Group, error)
	CreateGroup(ctx context.Context, g *Group) (*Group, error)
	UpdateGroup(ctx context.Context, g *Group) (*Group, error)
	DeleteGroup(ctx context.Context, id string) error
}

// Normalize canonicalizes a group before validation.
func (g *GroupDefinition) Normalize() {
	g.Name = strings.TrimSpace(g.Name)
	g.Description = strings.TrimSpace(g.Description)
	g.BaseURL = strings.TrimRight(strings.TrimSpace(g.BaseURL), "/")
	if g.Headers == nil {
		g.Headers = []KeyValue{}
	}
	for i := range g.Headers {
		g.Headers[i].Name = strings.TrimSpace(g.Headers[i].Name)
	}
	normalizeAuth(&g.Auth)
}

// Validate checks a normalized group.
func (g *GroupDefinition) Validate() error {
	if g.Name == "" || len(g.Name) > maxNameLen {
		return invalid("name is required (max %d characters)", maxNameLen)
	}
	if len(g.Description) > maxDescriptionLen {
		return invalid("description is too long (max %d characters)", maxDescriptionLen)
	}
	if g.BaseURL != "" {
		if anyBraces.MatchString(g.BaseURL) || strings.ContainsAny(g.BaseURL, "{}") {
			return invalid("base_url cannot contain placeholders")
		}
		if strings.ContainsAny(g.BaseURL, "?#") {
			return invalid("base_url cannot have a query or fragment: put them in the methods")
		}
		if err := validateURL(g.BaseURL); err != nil {
			return fmt.Errorf("base_url: %w", err)
		}
	}
	if err := validateHeaders(g.Headers); err != nil {
		return err
	}
	for _, h := range g.Headers {
		for _, m := range anyBraces.FindAllString(h.Value, -1) {
			sub := placeholder.FindStringSubmatch(m)
			if sub == nil || sub[0] != m {
				return invalid("malformed placeholder %q", m)
			}
			if !strings.HasPrefix(sub[1], varPrefix) {
				return invalid("group headers can only use variables ({{vars.NAME}}), not {{%s}}", sub[1])
			}
		}
	}
	if err := validateAuth(g.Auth); err != nil {
		return err
	}
	if g.Auth.Type != AuthNone && g.BaseURL == "" {
		return invalid("a group needs a base_url to hold credentials: they are only sent to it")
	}
	return nil
}

// ListGroups returns the groups of a user.
func (s *Service) ListGroups(ctx context.Context, ownerID string) ([]*Group, error) {
	return s.groups.ListGroups(ctx, ownerID)
}

// ListAllGroups returns every group (admins).
func (s *Service) ListAllGroups(ctx context.Context) ([]*Group, error) {
	return s.groups.ListAllGroups(ctx)
}

// GetGroup returns a group.
func (s *Service) GetGroup(ctx context.Context, id string) (*Group, error) {
	if _, err := uuid.Parse(id); err != nil || s.groups == nil {
		return nil, ErrGroupNotFound
	}
	return s.groups.GetGroup(ctx, id)
}

// CreateGroup validates and stores a group of ownerID.
func (s *Service) CreateGroup(ctx context.Context, in GroupInput, ownerID string) (*Group, error) {
	in.Normalize()
	if err := in.Validate(); err != nil {
		return nil, err
	}
	existing, err := s.groups.ListGroups(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	if len(existing) >= maxGroupsPerOwner {
		return nil, invalid("at most %d groups", maxGroupsPerOwner)
	}
	g := &Group{ID: uuid.NewString(), OwnerID: ownerID, GroupDefinition: in.GroupDefinition}
	if err := s.checkGroupVariables(ctx, g); err != nil {
		return nil, err
	}
	if in.Secret != nil && *in.Secret != "" && in.Auth.Type != AuthNone {
		if err := s.setGroupSecret(g, *in.Secret); err != nil {
			return nil, err
		}
	}
	return s.groups.CreateGroup(ctx, g)
}

// UpdateGroup replaces a group's definition. Stored credentials are kept unless replaced or cleared, but
// not when the base URL's scheme or host changes (ErrSecretOriginChanged). A group with methods cannot
// switch between having a base URL and not having one: their URLs would stop making sense.
func (s *Service) UpdateGroup(ctx context.Context, existing *Group, in GroupInput) (*Group, error) {
	in.Normalize()
	if err := in.Validate(); err != nil {
		return nil, err
	}
	if (existing.BaseURL == "") != (in.BaseURL == "") {
		methods, err := s.repo.ListByGroup(ctx, existing.ID)
		if err != nil {
			return nil, err
		}
		if len(methods) > 0 {
			names := make([]string, 0, len(methods))
			for _, m := range methods {
				names = append(names, m.Name)
			}
			sort.Strings(names)
			return nil, fmt.Errorf("%w: adding or removing the base url would break %s", ErrGroupInUse, strings.Join(names, ", "))
		}
	}
	g := *existing
	g.GroupDefinition = in.GroupDefinition
	if err := s.checkGroupVariables(ctx, &g); err != nil {
		return nil, err
	}
	switch {
	case in.Auth.Type == AuthNone:
		g.SecretCiphertext = ""
	case in.Secret != nil && *in.Secret == "":
		g.SecretCiphertext = ""
	case in.Secret != nil:
		if err := s.setGroupSecret(&g, *in.Secret); err != nil {
			return nil, err
		}
	case existing.SecretCiphertext != "" && origin(existing.BaseURL) != origin(in.BaseURL):
		return nil, ErrSecretOriginChanged
	}
	g.HasSecret = g.SecretCiphertext != ""
	return s.groups.UpdateGroup(ctx, &g)
}

// DeleteGroup removes a group and its methods.
func (s *Service) DeleteGroup(ctx context.Context, id string) error {
	return s.groups.DeleteGroup(ctx, id)
}

// checkGroupVariables checks that the variables in the group's headers exist and, for secret ones, may
// be sent to its base URL.
func (s *Service) checkGroupVariables(ctx context.Context, g *Group) error {
	d := Definition{URL: g.BaseURL, Headers: g.Headers}
	vars, err := s.resolveVariables(ctx, g.OwnerID, &d)
	if err != nil || g.BaseURL == "" {
		return err
	}
	_, err = effectiveURL(g.BaseURL, vars)
	return err
}

func (s *Service) setGroupSecret(g *Group, secret string) error {
	if !s.box.Configured() {
		return ErrSecretsNotConfigured
	}
	if len(secret) > maxSecretLen || strings.ContainsAny(secret, "\r\n\x00") {
		return invalid("the secret is not valid")
	}
	sealed, err := s.box.Seal(secret, g.ID)
	if err != nil {
		return err
	}
	g.SecretCiphertext, g.HasSecret = sealed, true
	return nil
}

// loadGroup returns the group a definition is a method of (nil when standalone). It must belong to
// ownerID: a method cannot use another user's base URL or credentials.
func (s *Service) loadGroup(ctx context.Context, d *Definition, ownerID string) (*Group, error) {
	if d.GroupID == "" {
		return nil, nil
	}
	g, err := s.GetGroup(ctx, d.GroupID)
	if err != nil {
		return nil, err
	}
	if g.OwnerID != ownerID {
		return nil, ErrGroupNotFound
	}
	return g, nil
}

// withGroup is the request a method sends: the group's base URL before its path, the group's headers
// before its own, and the group's auth when the group has a base URL.
func withGroup(d *Definition, g *Group) *Definition {
	if g == nil {
		return d
	}
	e := *d
	if g.BaseURL != "" {
		e.URL = g.BaseURL + d.URL
		e.Auth = g.Auth
	}
	if len(g.Headers) > 0 {
		own := make(map[string]bool, len(d.Headers))
		for _, h := range d.Headers {
			own[strings.ToLower(h.Name)] = true
		}
		headers := make([]KeyValue, 0, len(g.Headers)+len(d.Headers))
		for _, h := range g.Headers {
			if !own[strings.ToLower(h.Name)] {
				headers = append(headers, h)
			}
		}
		e.Headers = append(headers, d.Headers...)
	}
	return &e
}

// groupSecret returns the secret a method of g sends: the group's when it has a base URL.
func (s *Service) groupSecret(g *Group) (string, error) {
	if g.SecretCiphertext == "" {
		return "", nil
	}
	if !s.box.Configured() {
		return "", ErrSecretsNotConfigured
	}
	return s.box.Open(g.SecretCiphertext, g.ID)
}
