package admin_test

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/store"
)

const (
	wrongPassword = "wrong wrong wrong wrong"
	newPassword   = "another very long password"
)

// countSleeps records login delays instead of waiting.
func countSleeps(n *atomic.Int32) fxOpt {
	return func(d *admin.Deps, _ *fx) {
		d.Sleep = func(context.Context, time.Duration) error { n.Add(1); return nil }
	}
}

func TestLoginSlowsOneAddressAndOneAccount(t *testing.T) {
	var slept atomic.Int32
	f := newFx(t, countSleeps(&slept))

	var refused int
	for i := range 100 {
		if f.login(fmt.Sprintf("u%d@example.com", i), wrongPassword, nil, "192.0.2.9:1").Code == 429 {
			refused++
		}
	}
	if refused != 70 {
		t.Errorf("100 emails from one address: %d refused, want 70", refused)
	}

	slept.Store(0)
	for i := range 100 {
		r := f.login(adminEmail, wrongPassword, nil, fmt.Sprintf("198.51.100.%d:1", i))
		if r.Code != 401 {
			t.Fatalf("address %d = %d", i, r.Code)
		}
	}
	if got := slept.Load(); got != 90 {
		t.Errorf("100 addresses on one account: %d delayed, want 90", got)
	}
	// The owner is slowed, never locked out.
	if r := f.login(adminEmail, adminPassword, nil, "203.0.113.1:1"); r.Code != 200 {
		t.Errorf("owner during the attack = %d %s", r.Code, r.Body)
	}
}

func TestLoginBodyHasNoTokenForBrowsers(t *testing.T) {
	f := newFx(t)
	for name, h := range map[string]http.Header{
		"origin":    {"Origin": {"http://gw.test"}},
		"sec-fetch": {"Sec-Fetch-Mode": {"cors"}},
	} {
		r := f.login(adminEmail, adminPassword, h, "")
		var lb loginBody
		r.JSON(t, &lb)
		cs := (&http.Response{Header: r.Header}).Cookies()
		if r.Code != 200 || lb.Token != "" || len(cs) != 1 || cs[0].Value == "" {
			t.Errorf("%s: %d token %q cookies %d", name, r.Code, lb.Token, len(cs))
		}
	}
}

func TestCookieSecureFollowsPublicURL(t *testing.T) {
	for url, want := range map[string]bool{"": false, "http://gw.example.test": false, "HTTPS://gw.example.test": true} {
		f := newFx(t, func(d *admin.Deps, _ *fx) { d.PublicURL = url })
		cs := (&http.Response{Header: f.login(adminEmail, adminPassword, nil, "").Header}).Cookies()
		if len(cs) != 1 || cs[0].Secure != want {
			t.Errorf("public URL %q: cookies %v, want Secure=%v", url, cs, want)
		}
	}
}

func TestDuplicateAuthorization(t *testing.T) {
	f := newFx(t)
	for _, path := range []string{apiBase + "/auth/me", apiBase + "/auth/login"} {
		h := http.Header{"Authorization": {"Bearer " + f.token, "Bearer " + f.token}}
		r := f.send(req{method: "GET", path: path, header: h})
		if r.Code != 400 {
			t.Errorf("%s = %d, want 400", path, r.Code)
		}
	}
}

func TestChangePassword(t *testing.T) {
	f := newFx(t)
	u := f.mkUser("viewer@example.com", store.RoleViewer, nil)
	mine, other, admins := f.newSession(u.ID), f.newSession(u.ID), f.token
	change := func(current, next string) resp {
		return f.send(req{method: "POST", path: apiBase + "/auth/password", token: mine,
			body: map[string]string{"current_password": current, "new_password": next}})
	}
	me := func(tok string) int { return f.send(req{method: "GET", path: apiBase + "/auth/me", token: tok}).Code }

	if r := change(wrongPassword, newPassword); r.Code != 400 || r.errCode(t) != "invalid_credentials" {
		t.Errorf("wrong current = %d %s", r.Code, r.Body)
	}
	if r := change(adminPassword, "short"); r.Code != 400 {
		t.Errorf("short new = %d", r.Code)
	}
	if me(other) != 200 {
		t.Fatal("a refused change ended a session")
	}
	if r := change(adminPassword, newPassword); r.Code != 204 {
		t.Fatalf("change = %d %s", r.Code, r.Body)
	}
	if got := me(other); got != 401 {
		t.Errorf("other session = %d, want 401", got)
	}
	if me(mine) != 200 || me(admins) != 200 {
		t.Error("the calling session or another user's session was ended")
	}
	if r := f.login(u.Email, adminPassword, nil, ""); r.Code != 401 {
		t.Errorf("old password = %d", r.Code)
	}
	if r := f.login(u.Email, newPassword, nil, ""); r.Code != 200 {
		t.Errorf("new password = %d", r.Code)
	}
	for range 10 {
		change(wrongPassword, newPassword)
	}
	if r := change(newPassword, adminPassword); r.Code != 429 {
		t.Errorf("guessing through a session = %d, want 429", r.Code)
	}
}
