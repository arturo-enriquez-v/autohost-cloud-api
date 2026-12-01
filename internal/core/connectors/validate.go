// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package connectors

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/arturo/autohost-cloud-api/internal/platform/safehttp"
)

// Limits on a definition.
const (
	maxNameLen        = 100
	maxDescriptionLen = 500
	maxURLLen         = 2048
	maxHeaders        = 30
	maxHeaderValueLen = 4096
	maxBodyLen        = 64 << 10
	maxParams         = 20
	maxParamValueLen  = 2048
	maxFields         = 30
	maxPathLen        = 256
	maxCacheTTL       = 3600
	maxTimeout        = 30
	defaultTimeout    = 15
	maxSecretLen      = 4096
)

// varPrefix marks a variable in a placeholder: {{vars.NAME}}.
const varPrefix = "vars."

var (
	paramNameRe  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	headerNameRe = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]{1,128}$")
	placeholder  = regexp.MustCompile(`\{\{\s*((?:vars\.)?[A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)
	// baseVar is a variable at the very start of the URL, used as its base ("{{vars.API}}/users").
	baseVar = regexp.MustCompile(`^\{\{\s*vars\.([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)
	// anyBraces finds "{{" so malformed placeholders are reported instead of sent literally.
	anyBraces = regexp.MustCompile(`\{\{[^}]*\}\}`)
)

// Headers the client sets itself; letting users set them would break or smuggle the request.
var forbiddenHeaders = map[string]bool{
	"host": true, "content-length": true, "transfer-encoding": true, "connection": true,
	"te": true, "trailer": true, "upgrade": true, "proxy-authorization": true, "keep-alive": true,
}

var allowedMethods = map[string]bool{
	http.MethodGet: true, http.MethodPost: true, http.MethodPut: true,
	http.MethodPatch: true, http.MethodDelete: true, http.MethodHead: true,
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Normalize fills defaults and canonicalizes a definition before validation.
func (d *Definition) Normalize() {
	d.GroupID = strings.TrimSpace(d.GroupID)
	d.Name = strings.TrimSpace(d.Name)
	d.Description = strings.TrimSpace(d.Description)
	d.Kind = strings.ToLower(strings.TrimSpace(d.Kind))
	d.Method = strings.ToUpper(strings.TrimSpace(d.Method))
	d.URL = strings.TrimSpace(d.URL)
	d.BodyType = strings.ToLower(strings.TrimSpace(d.BodyType))
	if d.BodyType == "" {
		d.BodyType = BodyNone
	}
	if d.BodyType == BodyNone {
		d.Body = ""
	}
	normalizeAuth(&d.Auth)
	for i := range d.Headers {
		d.Headers[i].Name = strings.TrimSpace(d.Headers[i].Name)
	}
	for i := range d.Params {
		p := &d.Params[i]
		p.Name = strings.TrimSpace(p.Name)
		p.Type = strings.ToLower(strings.TrimSpace(p.Type))
		if p.Type == "" {
			p.Type = ParamString
		}
	}
	d.Response.Root = strings.TrimSpace(d.Response.Root)
	d.Response.View = strings.ToLower(strings.TrimSpace(d.Response.View))
	if d.Response.View == "" {
		d.Response.View = ViewJSON
	}
	for i := range d.Response.Fields {
		d.Response.Fields[i].Path = strings.TrimSpace(d.Response.Fields[i].Path)
		d.Response.Fields[i].Label = strings.TrimSpace(d.Response.Fields[i].Label)
	}
	if d.Kind == KindAction {
		d.CacheTTLSeconds = 0
	}
	if d.TimeoutSeconds == 0 {
		d.TimeoutSeconds = defaultTimeout
	}
	if d.Headers == nil {
		d.Headers = []KeyValue{}
	}
	if d.Params == nil {
		d.Params = []Param{}
	}
	if d.Response.Fields == nil {
		d.Response.Fields = []FieldMapping{}
	}
}

func normalizeAuth(a *Auth) {
	a.Type = strings.ToLower(strings.TrimSpace(a.Type))
	if a.Type == "" {
		a.Type = AuthNone
	}
	a.In = strings.ToLower(strings.TrimSpace(a.In))
	a.Name = strings.TrimSpace(a.Name)
	switch a.Type {
	case AuthNone, AuthBearer:
		*a = Auth{Type: a.Type}
	case AuthAPIKey:
		if a.In == "" {
			a.In = APIKeyInHeader
		}
		a.Username = ""
	case AuthBasic:
		a.Name, a.In = "", ""
	}
}

// Validate checks a normalized standalone definition (or a method of a group without a base URL).
func (d *Definition) Validate() error { return d.ValidateIn(nil) }

// ValidateIn checks a normalized definition as a method of g (nil: standalone). In a group with a base
// URL the URL is a path relative to it and the group's credentials are used, so the method has none.
func (d *Definition) ValidateIn(g *Group) error {
	if d.Name == "" || len(d.Name) > maxNameLen {
		return invalid("name is required (max %d characters)", maxNameLen)
	}
	if len(d.Description) > maxDescriptionLen {
		return invalid("description is too long (max %d characters)", maxDescriptionLen)
	}
	if d.Kind != KindQuery && d.Kind != KindAction {
		return invalid("kind must be 'query' or 'action'")
	}
	if !allowedMethods[d.Method] {
		return invalid("method must be GET, POST, PUT, PATCH, DELETE or HEAD")
	}
	if g != nil && g.BaseURL != "" {
		if d.URL != "" && d.URL[0] != '/' && d.URL[0] != '?' {
			return invalid("in a group with a base url, url is a path that starts with / or ? (like /users?page={{page}})")
		}
		if d.Auth.Type != AuthNone {
			return invalid("the method of a group with a base url uses the group's credentials: set auth on the group")
		}
		if err := validateURL(g.BaseURL + d.URL); err != nil {
			return err
		}
	} else if _, ok := BaseVariable(d.URL); ok {
		// The host then comes from a variable that can change without editing the connector, so the
		// connector's own credentials (bound to its URL's origin) could end up elsewhere.
		if d.Auth.Type != AuthNone {
			return invalid("a connector whose URL starts with a variable cannot have its own credentials: keep the token in a secret variable")
		}
		if err := validateBaseVarURL(d.URL); err != nil {
			return err
		}
	} else if err := validateURL(d.URL); err != nil {
		return err
	}
	if err := validateHeaders(d.Headers); err != nil {
		return err
	}
	switch d.BodyType {
	case BodyNone, BodyJSON, BodyForm, BodyText:
	default:
		return invalid("body_type must be none, json, form or text")
	}
	if len(d.Body) > maxBodyLen {
		return invalid("body is too long (max %d bytes)", maxBodyLen)
	}
	if err := d.validateParams(); err != nil {
		return err
	}
	if err := validateAuth(d.Auth); err != nil {
		return err
	}
	if err := d.validateResponse(); err != nil {
		return err
	}
	if d.CacheTTLSeconds < 0 || d.CacheTTLSeconds > maxCacheTTL {
		return invalid("cache_ttl_seconds must be between 0 and %d", maxCacheTTL)
	}
	if d.TimeoutSeconds < 1 || d.TimeoutSeconds > maxTimeout {
		return invalid("timeout_seconds must be between 1 and %d", maxTimeout)
	}
	return nil
}

func validateHeaders(headers []KeyValue) error {
	if len(headers) > maxHeaders {
		return invalid("too many headers (max %d)", maxHeaders)
	}
	for _, h := range headers {
		if !headerNameRe.MatchString(h.Name) {
			return invalid("invalid header name %q", h.Name)
		}
		if forbiddenHeaders[strings.ToLower(h.Name)] {
			return invalid("header %q cannot be set", h.Name)
		}
		if len(h.Value) > maxHeaderValueLen || strings.ContainsAny(h.Value, "\r\n\x00") {
			return invalid("invalid value for header %q", h.Name)
		}
	}
	return nil
}

// BaseVariable returns the name of the variable a URL starts with ("{{vars.API}}/users" → "API").
func BaseVariable(rawURL string) (string, bool) {
	m := baseVar.FindStringSubmatch(rawURL)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// validateBaseVarURL checks a URL that starts with a variable: what follows must be a path or a query
// (the variable gives scheme and host). The full URL is checked again when the variable is known.
func validateBaseVarURL(raw string) error {
	if len(raw) > maxURLLen {
		return invalid("url is too long (max %d characters)", maxURLLen)
	}
	rest := raw[len(baseVar.FindString(raw)):]
	if rest != "" && rest[0] != '/' && rest[0] != '?' {
		return invalid("after the base variable the url must continue with / or ?")
	}
	if strings.ContainsAny(rest, " \r\n\t\x00") {
		return invalid("url must not contain spaces or control characters")
	}
	if _, err := url.Parse("https://base.invalid" + placeholder.ReplaceAllString(rest, "x")); err != nil {
		return invalid("url is not valid")
	}
	return nil
}

// withBase replaces the base variable of a URL by its value and checks the result like a fixed URL.
func withBase(rawURL, value string) (string, error) {
	if strings.ContainsAny(value, "{}") {
		return "", invalid("the base url variable cannot contain { or }")
	}
	full := strings.TrimRight(value, "/") + rawURL[len(baseVar.FindString(rawURL)):]
	if err := validateURL(full); err != nil {
		return "", fmt.Errorf("base url variable: %w", err)
	}
	return full, nil
}

// VariableRefs returns the variables a definition uses, without duplicates.
func (d *Definition) VariableRefs() []string {
	texts := []string{d.URL, d.Body}
	for _, h := range d.Headers {
		texts = append(texts, h.Value)
	}
	seen := map[string]bool{}
	var out []string
	for _, t := range texts {
		for _, m := range placeholder.FindAllStringSubmatch(t, -1) {
			if name, ok := strings.CutPrefix(m[1], varPrefix); ok && !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	return out
}

// validateURL requires an absolute http(s) URL whose scheme, host and port are fixed: placeholders may
// only appear in the path and query, so running a connector cannot change the server it talks to.
func validateURL(raw string) error {
	if raw == "" || len(raw) > maxURLLen {
		return invalid("url is required (max %d characters)", maxURLLen)
	}
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok {
		return invalid("url must start with http:// or https://")
	}
	if s := strings.ToLower(scheme); s != "http" && s != "https" {
		return invalid("url must start with http:// or https://")
	}
	authority := rest
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		authority = rest[:i]
	}
	if strings.Contains(authority, "{") || strings.Contains(authority, "}") {
		return invalid("placeholders are not allowed in the url host")
	}
	u, err := url.Parse(placeholder.ReplaceAllString(raw, "x"))
	if err != nil || u.Host == "" {
		return invalid("url is not valid")
	}
	if u.User != nil {
		return invalid("put credentials in auth, not in the url")
	}
	if strings.ContainsAny(raw, " \r\n\t\x00") {
		return invalid("url must not contain spaces or control characters")
	}
	if err := safehttp.CheckHost(u.Hostname()); err != nil {
		return invalid("url host is not allowed")
	}
	return nil
}

func (d *Definition) validateParams() error {
	if len(d.Params) > maxParams {
		return invalid("too many params (max %d)", maxParams)
	}
	declared := make(map[string]bool, len(d.Params))
	for _, p := range d.Params {
		if !paramNameRe.MatchString(p.Name) {
			return invalid("invalid param name %q (letters, digits and _)", p.Name)
		}
		if declared[p.Name] {
			return invalid("duplicate param %q", p.Name)
		}
		declared[p.Name] = true
		if p.Type != ParamString && p.Type != ParamNumber && p.Type != ParamBoolean {
			return invalid("param %q: type must be string, number or boolean", p.Name)
		}
		if len(p.Label) > maxNameLen || len(p.Description) > maxDescriptionLen {
			return invalid("param %q: label or description too long", p.Name)
		}
		if p.Default != "" {
			if _, err := normalizeValue(p, p.Default); err != nil {
				return invalid("param %q: default value does not match its type", p.Name)
			}
		}
	}
	// Every placeholder must be a declared param, and "{{" must only appear as a valid placeholder.
	texts := []string{d.URL, d.Body}
	for _, h := range d.Headers {
		texts = append(texts, h.Value)
	}
	for _, t := range texts {
		for _, m := range anyBraces.FindAllString(t, -1) {
			sub := placeholder.FindStringSubmatch(m)
			if sub == nil || sub[0] != m {
				return invalid("malformed placeholder %q", m)
			}
			if strings.HasPrefix(sub[1], varPrefix) {
				continue // checked against the owner's variables by the service
			}
			if !declared[sub[1]] {
				return invalid("placeholder {{%s}} is not a declared param", sub[1])
			}
		}
	}
	return nil
}

func validateAuth(a Auth) error {
	switch a.Type {
	case AuthNone, AuthBearer:
	case AuthAPIKey:
		if a.In != APIKeyInHeader && a.In != APIKeyInQuery {
			return invalid("auth.in must be 'header' or 'query'")
		}
		if a.In == APIKeyInHeader {
			if !headerNameRe.MatchString(a.Name) || forbiddenHeaders[strings.ToLower(a.Name)] {
				return invalid("auth.name must be a valid header name")
			}
		} else if !paramNameRe.MatchString(strings.ReplaceAll(a.Name, "-", "_")) {
			return invalid("auth.name must be a valid query parameter name")
		}
	case AuthBasic:
		if len(a.Username) > maxNameLen || strings.ContainsAny(a.Username, ":\r\n") {
			return invalid("auth.username is not valid")
		}
	default:
		return invalid("auth.type must be none, bearer, api_key or basic")
	}
	return nil
}

func (d *Definition) validateResponse() error {
	switch d.Response.View {
	case ViewJSON, ViewTable, ViewValue, ViewList:
	default:
		return invalid("response.view must be json, table, value or list")
	}
	if d.Response.Root != "" {
		if _, err := parsePath(d.Response.Root); err != nil {
			return invalid("response.root: %v", err)
		}
	}
	if len(d.Response.Fields) > maxFields {
		return invalid("too many response fields (max %d)", maxFields)
	}
	for _, f := range d.Response.Fields {
		if f.Label == "" || len(f.Label) > maxNameLen {
			return invalid("every response field needs a label (max %d characters)", maxNameLen)
		}
		if _, err := parsePath(f.Path); err != nil {
			return invalid("response field %q: %v", f.Label, err)
		}
	}
	return nil
}

// normalizeValue checks a value against its param type and returns its canonical text.
func normalizeValue(p Param, v string) (string, error) {
	if len(v) > maxParamValueLen {
		return "", fmt.Errorf("value too long")
	}
	switch p.Type {
	case ParamNumber:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return "", fmt.Errorf("not a number")
		}
		return strconv.FormatFloat(f, 'f', -1, 64), nil
	case ParamBoolean:
		b, err := strconv.ParseBool(strings.TrimSpace(v))
		if err != nil {
			return "", fmt.Errorf("not a boolean")
		}
		return strconv.FormatBool(b), nil
	default:
		return v, nil
	}
}

// origin returns the scheme and authority of a validated connector URL.
func origin(raw string) string {
	scheme, rest, _ := strings.Cut(raw, "://")
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	return strings.ToLower(scheme) + "://" + strings.ToLower(rest)
}
