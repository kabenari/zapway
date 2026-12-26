package admin_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

type loginBody struct {
	Token     string `json:"token"`
	ExpiresAt string `json:"expires_at"`
	User      struct {
		ID, OrgID, Email, Name, Role string
	} `json:"user"`
}

func (f *fx) login(email, password string, header http.Header, remote string) resp {
	f.t.Helper()
	return f.send(req{method: "POST", path: apiBase + "/auth/login", header: header, remote: remote,
		body: map[string]string{"email": email, "password": password}})
}

func (f *fx) mkUser(email string, role store.Role, mutate func(*store.User)) store.User {
	f.t.Helper()
	hash, err := f.hasher.Hash(context.Background(), secrets.NewSecret(adminPassword))
	if err != nil {
		f.t.Fatal(err)
	}
	u := store.User{OrgID: f.orgID, Email: email, Name: "U", Role: role, AuthSource: "local", PasswordHash: hash}
	if mutate != nil {
		mutate(&u)
	}
	u, err = f.st.CreateUser(context.Background(), u)
	if err != nil {
		f.t.Fatal(err)
	}
	return u
}

func TestAuthRequired(t *testing.T) {
	f := newFx(t)
	member := f.mkUser("member@example.com", store.RoleMember, nil)
	_, vkey := f.mkKey("data-plane-key")

	for _, rt := range admin.Routes() {
		if rt.Public {
			continue
		}
		path := apiBase + strings.NewReplacer("{id}", "x", "{cred_id}", "y").Replace(rt.Path)
		name := rt.Method + " " + rt.Path
		t.Run(name, func(t *testing.T) {
			if got := f.send(req{method: rt.Method, path: path}); got.Code != 401 {
				t.Errorf("no credentials = %d, want 401", got.Code)
			}
			if got := f.send(req{method: rt.Method, path: path, token: vkey}); got.Code != 401 {
				t.Errorf("virtual key = %d, want 401", got.Code)
			}
			if got := f.send(req{method: rt.Method, path: path, token: "zws_notasession"}); got.Code != 401 {
				t.Errorf("unknown session = %d, want 401", got.Code)
			}
			if !slices.Contains(rt.Roles, "member") {
				if got := f.send(req{method: rt.Method, path: path, token: f.newSession(member.ID)}); got.Code != 403 {
					t.Errorf("member session = %d, want 403", got.Code)
				}
			}
			got := f.send(req{method: rt.Method, path: path, token: f.newSession(f.adminID)})
			if got.Code == 401 || got.Code == 403 {
				t.Errorf("admin session = %d, want past auth", got.Code)
			}
		})
	}
}

func TestLogin(t *testing.T) {
	tests := []struct {
		name       string
		header     http.Header
		wantSecure bool
	}{
		{"plain http", nil, false},
		{"forwarded proto is ignored", http.Header{"X-Forwarded-Proto": {"https"}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFx(t)
			r := f.login(" Admin@Example.com ", adminPassword, tt.header, "")
			if r.Code != 200 {
				t.Fatalf("login = %d %s", r.Code, r.Body)
			}
			var lb loginBody
			r.JSON(t, &lb)
			if !strings.HasPrefix(lb.Token, auth.TokenPrefix) || lb.User.Role != "admin" || lb.User.ID != f.adminID {
				t.Errorf("body = %+v", lb)
			}
			if strings.Contains(string(r.Body), "pbkdf2") || strings.Contains(string(r.Body), "password") {
				t.Errorf("login body leaks password material: %s", r.Body)
			}
			cs := (&http.Response{Header: r.Header}).Cookies()
			if len(cs) != 1 || cs[0].Name != "zw_session" || cs[0].Value != lb.Token {
				t.Fatalf("cookies = %v", cs)
			}
			c := cs[0]
			if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Secure != tt.wantSecure || c.MaxAge <= 0 {
				t.Errorf("cookie attributes = %+v", c)
			}
			me := f.send(req{method: "GET", path: apiBase + "/auth/me", token: lb.Token})
			if me.Code != 200 {
				t.Errorf("me = %d", me.Code)
			}
		})
	}
}

func TestLoginRequestValidation(t *testing.T) {
	f := newFx(t)
	for name, body := range map[string]any{
		"missing password": map[string]string{"email": adminEmail},
		"missing email":    map[string]string{"password": adminPassword},
		"unknown field":    map[string]string{"email": adminEmail, "password": adminPassword, "x": "y"},
	} {
		t.Run(name, func(t *testing.T) {
			if r := f.send(req{method: "POST", path: apiBase + "/auth/login", body: body}); r.Code != 400 {
				t.Errorf("= %d, want 400", r.Code)
			}
		})
	}
}

func TestLoginFailuresAreIndistinguishable(t *testing.T) {
	f := newFx(t)
	f.mkUser("disabled@example.com", store.RoleAdmin, func(u *store.User) { u.Disabled = true })
	f.mkUser("nohash@example.com", store.RoleAdmin, func(u *store.User) { u.PasswordHash = "" })
	f.mkUser("sso@example.com", store.RoleAdmin, func(u *store.User) { u.AuthSource = "oidc" })

	cases := []struct{ name, email, pw string }{
		{"unknown email", "nobody@example.com", adminPassword},
		{"wrong password", adminEmail, "wrong wrong wrong wrong"},
		{"disabled user", "disabled@example.com", adminPassword},
		{"empty hash", "nohash@example.com", adminPassword},
		{"non-local auth source", "sso@example.com", adminPassword},
	}
	var first resp
	for i, c := range cases {
		r := f.login(c.email, c.pw, nil, "")
		if r.Code != 401 || r.errCode(t) != "invalid_credentials" {
			t.Errorf("%s: %d %s", c.name, r.Code, r.Body)
		}
		if i == 0 {
			first = r
		} else if string(r.Body) != string(first.Body) {
			t.Errorf("%s: body differs from %q: %s", c.name, cases[0].name, r.Body)
		}
	}
}

func TestLoginThrottle(t *testing.T) {
	f := newFx(t)
	bad := func(remote string) resp { return f.login(adminEmail, "wrong wrong wrong wrong", nil, remote) }
	for i := range 10 {
		if r := bad("192.0.2.9:1"); r.Code != 401 {
			t.Fatalf("failure %d = %d", i+1, r.Code)
		}
	}
	r := bad("192.0.2.9:1")
	if r.Code != 429 || r.errCode(t) != "rate_limited" || r.Header.Get("Retry-After") == "" {
		t.Errorf("11th failure = %d %s retry-after=%q", r.Code, r.Body, r.Header.Get("Retry-After"))
	}
	if r := f.login(adminEmail, adminPassword, nil, "192.0.2.9:1"); r.Code != 429 {
		t.Errorf("correct password while blocked = %d, want 429", r.Code)
	}
	if r := f.login(adminEmail, adminPassword, nil, "198.51.100.1:1"); r.Code != 200 {
		t.Errorf("another IP = %d, want 200", r.Code)
	}
	// A success resets the counter for its own key.
	for range 9 {
		bad("203.0.113.5:1")
	}
	if r := f.login(adminEmail, adminPassword, nil, "203.0.113.5:1"); r.Code != 200 {
		t.Fatalf("success = %d", r.Code)
	}
	for i := range 10 {
		if r := bad("203.0.113.5:1"); r.Code != 401 {
			t.Fatalf("after reset, failure %d = %d", i+1, r.Code)
		}
	}
	// The window ends with the clock.
	f.clock.Advance(16 * time.Minute)
	if r := f.login(adminEmail, adminPassword, nil, "192.0.2.9:1"); r.Code != 200 {
		t.Errorf("after the window = %d, want 200", r.Code)
	}
}

func TestLoginRehashesOnSuccess(t *testing.T) {
	f := newFx(t)
	low := auth.NewHasher(auth.HasherOptions{Iterations: 10})
	old, err := low.Hash(t.Context(), secrets.NewSecret(adminPassword))
	if err != nil {
		t.Fatal(err)
	}
	u, err := f.st.GetUser(t.Context(), f.adminID)
	if err != nil {
		t.Fatal(err)
	}
	u.PasswordHash = old
	if _, err := f.st.UpdateUser(t.Context(), u); err != nil {
		t.Fatal(err)
	}
	if r := f.login(adminEmail, adminPassword, nil, ""); r.Code != 200 {
		t.Fatalf("login = %d", r.Code)
	}
	got, err := f.st.GetUser(t.Context(), f.adminID)
	if err != nil {
		t.Fatal(err)
	}
	if got.PasswordHash == old || !strings.HasPrefix(got.PasswordHash, "$pbkdf2-sha256$i=1000$") {
		t.Errorf("hash not upgraded: %q", got.PasswordHash)
	}
	if r := f.login(adminEmail, adminPassword, nil, ""); r.Code != 200 {
		t.Errorf("login with the new hash = %d", r.Code)
	}
}

func TestLogoutRevokesSession(t *testing.T) {
	f := newFx(t)
	var lb loginBody
	r := f.login(adminEmail, adminPassword, nil, "")
	r.JSON(t, &lb)

	out := f.send(req{method: "POST", path: apiBase + "/auth/logout", token: lb.Token})
	if out.Code != 204 {
		t.Fatalf("logout = %d", out.Code)
	}
	cs := (&http.Response{Header: out.Header}).Cookies()
	if len(cs) != 1 || cs[0].MaxAge >= 0 {
		t.Errorf("logout cookie = %v, want a clearing cookie", cs)
	}
	if got := f.send(req{method: "GET", path: apiBase + "/auth/me", token: lb.Token}); got.Code != 401 {
		t.Errorf("bearer after logout = %d, want 401", got.Code)
	}
	if got := f.send(req{method: "GET", path: apiBase + "/auth/me", cookie: lb.Token}); got.Code != 401 {
		t.Errorf("cookie after logout = %d, want 401", got.Code)
	}
}

func TestSessionRejectedWhenUserDisabledOrDeleted(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*fx, store.User)
	}{
		{"disabled", func(f *fx, u store.User) {
			u.Disabled = true
			if _, err := f.st.UpdateUser(t.Context(), u); err != nil {
				t.Fatal(err)
			}
		}},
		{"deleted", func(f *fx, u store.User) {
			if err := f.st.DeleteUser(t.Context(), u.ID); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFx(t)
			u := f.mkUser("second@example.com", store.RoleAdmin, nil)
			tok := f.newSession(u.ID)
			if got := f.send(req{method: "GET", path: apiBase + "/auth/me", token: tok}); got.Code != 200 {
				t.Fatalf("before = %d", got.Code)
			}
			tt.mutate(f, u)
			if got := f.send(req{method: "GET", path: apiBase + "/auth/me", token: tok}); got.Code != 401 {
				t.Errorf("after = %d, want 401", got.Code)
			}
			if _, ok := f.sessions.Lookup(tok); ok {
				t.Error("session was not revoked")
			}
		})
	}
}

func TestSessionExpiry(t *testing.T) {
	f := newFx(t)
	if got := f.do("GET", apiBase+"/auth/me", nil); got.Code != 200 {
		t.Fatalf("before = %d", got.Code)
	}
	f.clock.Advance(13 * time.Hour)
	if got := f.do("GET", apiBase+"/auth/me", nil); got.Code != 401 {
		t.Errorf("after the TTL = %d, want 401", got.Code)
	}
}

func TestCSRFOriginCheck(t *testing.T) {
	f := newFx(t)
	do := func(origin string, cookie bool) int {
		r := req{method: "POST", path: apiBase + "/providers", body: map[string]any{}, header: http.Header{}}
		if origin != "" {
			r.header.Set("Origin", origin)
		}
		if cookie {
			r.cookie = f.token
		} else {
			r.token = f.token
		}
		return f.send(r).Code
	}
	tests := []struct {
		name   string
		origin string
		cookie bool
		want   int // 403, or 400 meaning "passed the origin check, body rejected"
	}{
		{"cookie with foreign origin", "http://evil.test", true, 403},
		{"cookie with null origin", "null", true, 403},
		{"cookie with same origin", "http://gw.test", true, 400},
		{"cookie without origin", "", true, 400},
		{"bearer with foreign origin", "http://evil.test", false, 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := do(tt.origin, tt.cookie); got != tt.want {
				t.Errorf("= %d, want %d", got, tt.want)
			}
		})
	}
	// Safe methods are not origin-checked.
	r := f.send(req{method: "GET", path: apiBase + "/auth/me", cookie: f.token, header: http.Header{"Origin": {"http://evil.test"}}})
	if r.Code != 200 {
		t.Errorf("GET with foreign origin = %d, want 200", r.Code)
	}
}

func TestBootstrap(t *testing.T) {
	ctx := t.Context()
	h := auth.NewHasher(auth.HasherOptions{Iterations: 1_000})
	creds := admin.BootstrapOptions{Email: "boss@example.com", Password: secrets.NewSecret(adminPassword)}

	t.Run("empty store creates the org and an admin", func(t *testing.T) {
		f := newFxBare(t)
		res, err := admin.Bootstrap(ctx, f.st, h, creds)
		if err != nil || !res.OrgCreated || !res.Created || res.UserID == "" {
			t.Fatalf("res = %+v, err = %v", res, err)
		}
		org, err := f.st.GetOrg(ctx, res.OrgID)
		if err != nil || org.Slug != "default" {
			t.Errorf("org = %+v, %v", org, err)
		}
		u, err := f.st.GetUser(ctx, res.UserID)
		if err != nil || u.Role != store.RoleAdmin || u.AuthSource != "local" || u.Email != "boss@example.com" || u.PasswordHash == "" {
			t.Errorf("user = %+v, %v", u, err)
		}
	})
	t.Run("an existing admin is left alone and the password is ignored", func(t *testing.T) {
		f := newFxBare(t)
		if _, err := admin.Bootstrap(ctx, f.st, h, creds); err != nil {
			t.Fatal(err)
		}
		before, _ := f.st.ListUsers(ctx, mustOrg(t, f.st).ID)
		res, err := admin.Bootstrap(ctx, f.st, h, admin.BootstrapOptions{Email: "other@example.com", Password: secrets.NewSecret("another very long password")})
		if err != nil || res.Created || res.OrgCreated {
			t.Fatalf("res = %+v, err = %v", res, err)
		}
		after, _ := f.st.ListUsers(ctx, mustOrg(t, f.st).ID)
		if len(after) != 1 || after[0].PasswordHash != before[0].PasswordHash || after[0].Email != "boss@example.com" {
			t.Errorf("users changed: %+v", after)
		}
	})
	t.Run("an existing org is reused", func(t *testing.T) {
		f := newFxBare(t)
		seeded, err := f.st.CreateOrg(ctx, store.Org{Slug: "acme", Name: "Acme"})
		if err != nil {
			t.Fatal(err)
		}
		res, err := admin.Bootstrap(ctx, f.st, h, creds)
		if err != nil || res.OrgCreated || res.OrgID != seeded.ID || !res.Created {
			t.Fatalf("res = %+v, err = %v", res, err)
		}
		if orgs, _ := f.st.ListOrgs(ctx); len(orgs) != 1 {
			t.Errorf("orgs = %d, want 1", len(orgs))
		}
	})
	t.Run("no credentials and no admin", func(t *testing.T) {
		f := newFxBare(t)
		res, err := admin.Bootstrap(ctx, f.st, h, admin.BootstrapOptions{})
		if !errors.Is(err, admin.ErrNoAdmin) {
			t.Fatalf("err = %v, want ErrNoAdmin", err)
		}
		if res.OrgID == "" {
			t.Error("the org should still exist")
		}
	})
	t.Run("short password", func(t *testing.T) {
		f := newFxBare(t)
		_, err := admin.Bootstrap(ctx, f.st, h, admin.BootstrapOptions{Email: "a@example.com", Password: secrets.NewSecret("short")})
		if err == nil || !strings.Contains(err.Error(), "policy") || strings.Contains(err.Error(), "short") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("two concurrent calls create one admin", func(t *testing.T) {
		f := newFxBare(t)
		var wg sync.WaitGroup
		created := make(chan bool, 2)
		for range 2 {
			wg.Go(func() {
				res, err := admin.Bootstrap(ctx, f.st, h, creds)
				if err != nil {
					t.Error(err)
				}
				created <- res.Created
			})
		}
		wg.Wait()
		close(created)
		n := 0
		for c := range created {
			if c {
				n++
			}
		}
		users, _ := f.st.ListUsers(ctx, mustOrg(t, f.st).ID)
		if n != 1 || len(users) != 1 {
			t.Errorf("created = %d, users = %d; want 1 and 1", n, len(users))
		}
	})
}

func mustOrg(t *testing.T, st store.Store) store.Org {
	t.Helper()
	orgs, err := st.ListOrgs(t.Context())
	if err != nil || len(orgs) == 0 {
		t.Fatalf("orgs = %v, %v", orgs, err)
	}
	return orgs[0]
}
