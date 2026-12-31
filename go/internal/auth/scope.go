package auth

import (
	"strings"

	"github.com/rsxdalv/pository/go/internal/config"
	"github.com/rsxdalv/pository/go/internal/js"
)

// Allowed decides whether an OIDC identity may upload packageName. It returns
// the reason when it may not.
func Allowed(claims *js.Object, packageName string, c *config.Config, dynamic *js.Object) (bool, string, error) {
	if claims.Val("event_name") == any("pull_request") {
		return false, "pull_request events are not permitted", nil
	}
	static, _ := c.Value("oidcOverrides").(*js.Object)
	overrides := static.Clone().Assign(dynamic)
	repository := claims.Field("repository")
	if list := overrides.Val(repository); js.Truthy(list) {
		for _, want := range []string{"*", packageName} {
			ok, err := js.Includes(list, want, "overridePackages")
			if err != nil {
				return false, "", err
			}
			if ok {
				return true, "", nil
			}
		}
		return false, `Repository "` + repository + `" has an override but it does not include package "` + packageName + `"`, nil
	}

	repo, ok := claims.Val("repository").(string)
	if !ok {
		return false, "", errString("repository.split is not a function")
	}
	parts := strings.Split(repo, "/")
	owner, repoName := parts[0], "undefined"
	if len(parts) > 1 {
		repoName = parts[1]
	}
	allowedOwner, err := js.Includes(c.Or("oidcAllowedOwners", []any{"rsxdalv"}), owner, "allowedOwners")
	if err != nil {
		return false, "", err
	}
	if !allowedOwner {
		return false, `Owner "` + owner + `" is not in oidcAllowedOwners; add an oidcOverride to permit this repository`, nil
	}
	if js.Truthy(c.Or("oidcRequirePrivate", true)) && claims.Val("repository_visibility") != any("private") {
		return false, `Visibility "` + claims.Field("repository_visibility") + `" is not "private" (oidcRequirePrivate is enabled); add an oidcOverride to allow public/internal repos`, nil
	}
	suffixes, ok := c.Or("oidcAllowedSuffixes", []any{""}).([]any)
	if !ok {
		return false, "", errString("allowedSuffixes.some is not a function")
	}
	for _, s := range suffixes {
		// As in the TypeScript, a repository without "/" matches "undefined"+suffix.
		if packageName == repoName+js.ToString(s) {
			return true, "", nil
		}
	}
	note := `the package name must equal the repo name`
	if !(len(suffixes) == 1 && suffixes[0] == any("")) {
		quoted := make([]string, len(suffixes))
		for i, s := range suffixes {
			v := "(none)"
			if js.Truthy(s) {
				v = js.ToString(s)
			}
			quoted[i] = `"` + v + `"`
		}
		note = `the package name must be the repo name plus one of: ` + strings.Join(quoted, ", ")
	}
	return false, `Default rule: "` + packageName + `" does not match repo "` + repoName + `" (` + note + `); add an oidcOverride or configure oidcAllowedSuffixes`, nil
}

type errString string

func (e errString) Error() string { return string(e) }
