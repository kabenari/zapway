package admin

import "github.com/zapway/zapway/internal/store"

// RouteInfo describes one route for tests in package admin_test.
type RouteInfo struct {
	Method, Path, OperationID string
	Public                    bool
	Roles                     []string // built-in roles allowed, admin first
}

// Routes returns the route table without needing a configured handler.
func Routes() []RouteInfo {
	var out []RouteInfo
	for _, r := range (&api{}).routes() {
		var roles []string
		if r.Access != accPublic {
			for _, role := range []store.Role{store.RoleAdmin, store.RoleMember, store.RoleViewer} {
				if r.Access.allows(role) {
					roles = append(roles, string(role))
				}
			}
		}
		out = append(out, RouteInfo{r.Method, r.Path, r.OperationID, r.Access == accPublic, roles})
	}
	return out
}

// APIPrefix is the path prefix of every route.
const APIPrefix = apiPrefix
