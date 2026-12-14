package kinds

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"slices"
	"time"
)

// Profile is a security profile.
type Profile string

// Profiles.
const (
	ProfileLocal Profile = "local"
	ProfileServe Profile = "serve"
)

// DefaultTimezone is the time zone of a Project that names none.
const DefaultTimezone = "UTC"

// ProjectSpec is the spec of the one Project of a workspace. The short form
// of a workspace file writes the same fields at its root and under the
// project key; the Project's name is its metadata.name.
type ProjectSpec struct {
	Description string   `json:"description,omitzero"`
	Repository  string   `json:"repository,omitzero"`
	Homepage    string   `json:"homepage,omitzero"`
	License     string   `json:"license,omitzero"`
	Authors     []Author `json:"authors,omitzero"`
	// Timezone is an IANA time zone name.
	Timezone string  `json:"timezone,omitzero"`
	Profile  Profile `json:"profile,omitzero"`
	// Privilege sets how the kernel handles the password of a privilege.
	Privilege *PrivilegeSettings `json:"privilege,omitzero"`
	// Groups maps a group name to its principals.
	Groups   map[string][]string `json:"groups,omitzero"`
	Packages []string            `json:"packages,omitzero"`
	Include  []string            `json:"include,omitzero"`
	// Policies holds the items of the short policy form, each kept as a
	// value until the policy engine reads it.
	Policies []map[string]any `json:"policies,omitzero"`
	Traits   []TraitsOverride `json:"traits,omitzero"`
	// Shorthands holds every other member: the objects written under a root
	// key that a Definition claims as its shorthand.
	Shorthands map[string]any `json:",embed"`
}

// DefaultPrivilegeCache is how long the kernel keeps the password of a
// privilege in memory when the Project says nothing.
const DefaultPrivilegeCache = 5 * time.Minute

// PrivilegeSettings set how the kernel handles the password of a privilege.
type PrivilegeSettings struct {
	// Cache is how long the kernel keeps a password in memory; 0 keeps
	// none.
	Cache *CacheDuration `json:"cache,omitzero"`
}

// PrivilegeCache returns how long the kernel keeps the password of a
// privilege in memory: DefaultPrivilegeCache when the Project says
// nothing, and 0 when it keeps none.
func (p *ProjectSpec) PrivilegeCache() time.Duration {
	if p.Privilege == nil || p.Privilege.Cache == nil {
		return DefaultPrivilegeCache
	}
	return p.Privilege.Cache.D
}

// CacheDuration is a duration written as text, such as 10m, or the number
// 0 for none.
type CacheDuration struct {
	D time.Duration
}

// UnmarshalJSONFrom reads 0 or a duration such as 10m.
func (c *CacheDuration) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	tok, err := dec.ReadToken()
	if err != nil {
		return err
	}
	switch tok.Kind() {
	case '0':
		if tok.String() != "0" {
			return fmt.Errorf("a cache of %s: write 0 for none, or a duration such as 10m", tok.String())
		}
		c.D = 0
		return nil
	case '"':
		d, err := ParseDuration(tok.String())
		if err != nil {
			return err
		}
		c.D = d
		return nil
	default:
	}
	return fmt.Errorf("a cache is 0 or a duration such as 10m, not %s", tok.Kind())
}

// MarshalJSONTo writes 0, or the duration as text.
func (c CacheDuration) MarshalJSONTo(enc *jsontext.Encoder) error {
	if c.D == 0 {
		return enc.WriteToken(jsontext.Int(0))
	}
	return enc.WriteToken(jsontext.String(c.D.String()))
}

// Author is an author of a Project.
type Author struct {
	Name  string `json:"name,omitzero"`
	Email string `json:"email,omitzero"`
	URL   string `json:"url,omitzero"`
}

// TraitsOverride makes the traits of one Action heavier from a root file.
type TraitsOverride struct {
	Kind   string      `json:"kind"`
	Action string      `json:"action"`
	Set    OverrideSet `json:"set"`
}

// OverrideSet is the partial traits a root file sets on an Action, plus
// the agentic claim, which a root file may add but never remove.
type OverrideSet struct {
	Traits  `json:",embed"`
	Agentic *bool `json:"agentic,omitzero"`
}

// reservedKeys are the root keys of the short form, the fields of a
// Project, and the keys of a manifest.
var reservedKeys = []string{
	"up1x", "project", "groups", "packages", "include", "policies", "traits",
	"name", "description", "repository", "homepage", "license", "authors", "timezone", "profile",
	"privilege", "apiVersion", "kind", "metadata", "spec", "status",
}

// IsReservedKey reports whether k cannot be a shorthand, because the short
// form or a manifest already gives it a meaning.
func IsReservedKey(k string) bool {
	return slices.Contains(reservedKeys, k)
}

// projectSpec has the fields of ProjectSpec without its methods, so that
// UnmarshalJSONFrom can decode into it.
type projectSpec ProjectSpec

// UnmarshalJSONFrom decodes a ProjectSpec and rejects a member that is a
// reserved key instead of taking it as a shorthand.
func (p *ProjectSpec) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	var s projectSpec
	if err := jsonv2.UnmarshalDecode(dec, &s); err != nil {
		return err
	}
	for k := range s.Shorthands {
		if IsReservedKey(k) {
			return fmt.Errorf("project spec: %q is a reserved key, not a shorthand", k)
		}
	}
	*p = ProjectSpec(s)
	return nil
}

// TimezoneOrDefault returns the time zone, UTC when none is written.
func (p *ProjectSpec) TimezoneOrDefault() string {
	if p.Timezone == "" {
		return DefaultTimezone
	}
	return p.Timezone
}

// ProfileOrDefault returns the security profile, local when none is written.
func (p *ProjectSpec) ProfileOrDefault() Profile {
	if p.Profile == "" {
		return ProfileLocal
	}
	return p.Profile
}
