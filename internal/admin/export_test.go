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

// AuditedOperations and AuditExemptOperations name the routes that do and do
// not leave an audit event.
func AuditedOperations() map[string]string {
	out := map[string]string{}
	for id, op := range auditedOps {
		out[id] = op.action
	}
	return out
}

// AuditExemptOperations returns the non-GET routes that change nothing.
func AuditExemptOperations() map[string]bool { return auditExempt }
