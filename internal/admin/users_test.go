package admin_test

import (
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/store"
)

func (f *fx) signIn(email, password string) resp {
	f.t.Helper()
	return f.send(req{method: "POST", path: apiBase + "/auth/login", body: map[string]any{"email": email, "password": password}})
}

func TestUsersLifecycle(t *testing.T) {
	f := newFx(t)
	body := map[string]any{"email": " New@Example.com ", "name": "New", "role": "member", "password": userPassword}
	created := f.do("POST", apiBase+"/users", body)
	id := f.must(created, 201)
	if s := string(created.Body); !strings.Contains(s, `"new@example.com"`) || strings.Contains(s, "password") || strings.Contains(s, "pbkdf2") {
		t.Errorf("created user = %s", s)
	}
	for _, p := range []string{"/users", "/users/" + id} {
		if s := string(f.do("GET", apiBase+p, nil).Body); strings.Contains(s, "password") || strings.Contains(s, "pbkdf2") {
			t.Errorf("GET %s leaks password material: %s", p, s)
		}
	}
	f.must(f.do("POST", apiBase+"/users", body), 409)
	for name, bad := range map[string]map[string]any{
		"role":     {"email": "a@example.com", "name": "a", "role": "owner", "password": userPassword},
		"email":    {"email": "nobody", "name": "a", "role": "viewer", "password": userPassword},
		"password": {"email": "a@example.com", "name": "a", "role": "viewer", "password": "short"},
		"name":     {"email": "a@example.com", "name": "", "role": "viewer", "password": userPassword},
		"unknown":  {"email": "a@example.com", "name": "a", "role": "viewer", "password": userPassword, "auth_source": "oidc"},
	} {
		if r := f.do("POST", apiBase+"/users", bad); r.Code != 400 {
			t.Errorf("bad %s = %d", name, r.Code)
		}
	}

	if r := f.signIn("new@example.com", userPassword); r.Code != 200 {
		t.Fatalf("login = %d", r.Code)
	}
	tok := f.newSession(id)
	// A role change takes effect on the live session.
	f.must(f.do("PATCH", apiBase+"/users/"+id, map[string]any{"role": "viewer"}), 200)
	if r := f.as(tok, "GET", apiBase+"/users", nil); r.Code != 200 {
		t.Errorf("new viewer listing users = %d", r.Code)
	}

	// A new password ends sessions.
	const next = "a third long passphrase here"
	f.must(f.do("PATCH", apiBase+"/users/"+id, map[string]any{"password": next}), 200)
	if r := f.as(tok, "GET", apiBase+"/auth/me", nil); r.Code != 401 {
		t.Errorf("session after password reset = %d", r.Code)
	}
	if r := f.signIn("new@example.com", next); r.Code != 200 {
		t.Errorf("login with new password = %d", r.Code)
	}

	// Disabling ends sessions, and re-enabling does not bring them back.
	tok = f.newSession(id)
	f.must(f.do("PATCH", apiBase+"/users/"+id, map[string]any{"disabled": true}), 200)
	f.must(f.do("PATCH", apiBase+"/users/"+id, map[string]any{"disabled": false}), 200)
	if r := f.as(tok, "GET", apiBase+"/auth/me", nil); r.Code != 401 {
		t.Errorf("session after disable = %d", r.Code)
	}

	// A user who owns a key cannot be deleted.
	key := f.must(f.do("POST", apiBase+"/keys", keyBody("k", map[string]any{"user_id": id})), 201)
	f.must(f.do("DELETE", apiBase+"/users/"+id, nil), 409)
	f.must(f.do("DELETE", apiBase+"/keys/"+key, nil), 204)
	tok = f.newSession(id)
	f.must(f.do("DELETE", apiBase+"/users/"+id, nil), 204)
	if r := f.as(tok, "GET", apiBase+"/auth/me", nil); r.Code != 401 {
		t.Errorf("session after delete = %d", r.Code)
	}
	for _, secret := range []string{userPassword, next} {
		if strings.Contains(f.logs.String(), secret) {
			t.Error("a password reached the log")
		}
	}
}

func TestLastAdminCannotBeRemoved(t *testing.T) {
	f := newFx(t)
	self := apiBase + "/users/" + f.adminID
	for name, r := range map[string]resp{
		"demote":  f.do("PATCH", self, map[string]any{"role": "viewer"}),
		"disable": f.do("PATCH", self, map[string]any{"disabled": true}),
		"delete":  f.do("DELETE", self, nil),
	} {
		if r.Code != 409 || r.errCode(t) != "last_admin" {
			t.Errorf("%s the only admin = %d %s", name, r.Code, r.Body)
		}
	}
	// A disabled admin does not count as a second one.
	second, _ := f.addUser("second@example.com", "admin")
	f.must(f.do("PATCH", apiBase+"/users/"+second, map[string]any{"disabled": true}), 200)
	f.must(f.do("PATCH", self, map[string]any{"role": "member"}), 409)
	f.must(f.do("PATCH", apiBase+"/users/"+second, map[string]any{"disabled": false}), 200)
	f.must(f.do("PATCH", self, map[string]any{"role": "member"}), 200)
	secondTok := f.newSession(second)
	f.must(f.as(secondTok, "PATCH", apiBase+"/users/"+second, map[string]any{"role": "member"}), 409)
}

func TestTeamsLifecycleAndOrgIsolation(t *testing.T) {
	f := newFx(t)
	other := f.seedOtherOrg()
	team := f.must(f.do("POST", apiBase+"/teams", map[string]any{"slug": "core"}), 201)
	f.must(f.do("POST", apiBase+"/teams", map[string]any{"slug": "core"}), 409)
	f.must(f.do("POST", apiBase+"/teams", map[string]any{"slug": "a/b"}), 400)
	f.must(f.do("PATCH", apiBase+"/teams/"+team, map[string]any{"name": "Core team"}), 200)
	uid, _ := f.addUser("m@example.com", "member")
	f.must(f.do("POST", apiBase+"/teams/"+team+"/members", map[string]any{"user_id": uid}), 201)
	f.must(f.do("POST", apiBase+"/teams/"+team+"/members", map[string]any{"user_id": uid}), 409)
	f.must(f.do("POST", apiBase+"/teams/"+team+"/members", map[string]any{"user_id": "usr_nope"}), 400)
	var members listOf
	f.do("GET", apiBase+"/teams/"+team+"/members", nil).JSON(t, &members)
	if len(members.Data) != 1 || members.Data[0].UserID != uid || members.Data[0].Email != "m@example.com" {
		t.Errorf("members = %+v", members.Data)
	}

	// Another org's user and team do not exist here.
	theirUser, err := f.st.CreateUser(t.Context(), otherUser(other.orgID))
	if err != nil {
		t.Fatal(err)
	}
	f.must(f.do("GET", apiBase+"/users/"+theirUser.ID, nil), 404)
	f.must(f.do("PATCH", apiBase+"/users/"+theirUser.ID, map[string]any{"role": "viewer"}), 404)
	f.must(f.do("DELETE", apiBase+"/users/"+theirUser.ID, nil), 404)
	f.must(f.do("POST", apiBase+"/teams/"+team+"/members", map[string]any{"user_id": theirUser.ID}), 400)

	key := f.must(f.do("POST", apiBase+"/keys", keyBody("k", map[string]any{"team_id": team})), 201)
	f.must(f.do("DELETE", apiBase+"/teams/"+team, nil), 409)
	f.must(f.do("DELETE", apiBase+"/keys/"+key, nil), 204)
	f.must(f.do("DELETE", apiBase+"/teams/"+team, nil), 204)
	f.must(f.do("GET", apiBase+"/teams/"+team, nil), 404)
}

func otherUser(orgID string) store.User {
	return store.User{OrgID: orgID, Email: "them@example.com", Name: "them", Role: store.RoleAdmin, AuthSource: "local"}
}
