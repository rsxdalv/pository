// Package auth mirrors src/middleware: Authelia SSO, GitHub OIDC and the
// OIDC scope rules.
package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"
	"time"

	"github.com/rsxdalv/pository/go/internal/config"
	"github.com/rsxdalv/pository/go/internal/js"
	"github.com/rsxdalv/pository/go/internal/logx"
)

// SSOIdentity is the user nginx forwarded from Authelia.
type SSOIdentity struct {
	User   string
	Name   string
	Groups []string
}

// Header returns a request header as Node presents it: Authorization keeps the
// first value, other repeated headers are joined; bytes are read as latin1.
func Header(h http.Header, name string) (string, bool) {
	v := h.Values(name)
	if len(v) == 0 {
		return "", false
	}
	if strings.EqualFold(name, "Authorization") || strings.EqualFold(name, "Content-Type") ||
		strings.EqualFold(name, "User-Agent") || strings.EqualFold(name, "Referer") {
		return js.DecodeLatin1(v[0]), true
	}
	return js.DecodeLatin1(strings.Join(v, ", ")), true
}

func header(h http.Header, name string) string {
	v, _ := Header(h, name)
	return v
}

// SSORole maps Authelia groups to a role; "" means no access.
func SSORole(c *config.Config, groups []string) (string, error) {
	in := func(list any, name string) (bool, error) {
		for _, g := range groups {
			ok, err := js.Includes(list, g, name)
			if ok || err != nil {
				return ok, err
			}
		}
		return false, nil
	}
	if ok, err := in(c.Or("ssoAdminGroups", []any{"admins"}), "config.ssoAdminGroups"); ok || err != nil {
		return "admin", err
	}
	if ok, err := in(c.Or("ssoWriteGroups", []any{}), "config.ssoWriteGroups"); ok || err != nil {
		return "write", err
	}
	def := js.ToString(c.Or("ssoDefaultRole", "read"))
	if def == "none" {
		return "", nil
	}
	return def, nil
}

// SSO resolves a proxy-forwarded identity. It returns nil unless SSO is on and
// the shared secret matches.
func SSO(h http.Header, c *config.Config) (*js.Object, *SSOIdentity, error) {
	secret := c.SSOSecret()
	if secret == "" {
		return nil, nil, nil
	}
	provided := header(h, "X-Pository-Sso-Secret")
	a, b := sha256.Sum256([]byte(provided)), sha256.Sum256([]byte(secret))
	if provided == "" || subtle.ConstantTimeCompare(a[:], b[:]) != 1 {
		return nil, nil, nil
	}
	user := js.Trim(header(h, "Remote-User"))
	if user == "" {
		return nil, nil, nil
	}
	groups := []string{}
	for _, g := range strings.Split(header(h, "Remote-Groups"), ",") {
		if g = js.Trim(g); g != "" {
			groups = append(groups, g)
		}
	}
	role, err := SSORole(c, groups)
	// An empty configured default role is falsy, so it grants nothing.
	if err != nil || role == "" {
		return nil, nil, err
	}
	key := js.New(
		"id", "sso:"+user,
		"hash", "",
		"role", role,
		"createdAt", logx.ISOTime(time.Unix(0, 0)),
		"description", "Authelia SSO session",
	)
	return key, &SSOIdentity{User: user, Name: header(h, "Remote-Name"), Groups: groups}, nil
}
