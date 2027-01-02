package admin_test

import (
	"context"
	"net/http"
	"net/mail"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/clientaddr"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

type fakeMailer struct{ sent chan string }

func (m fakeMailer) SendMail(_ context.Context, to *mail.Address, _, body string) error {
	m.sent <- to.Address + "\n" + body
	return nil
}

func withMail(m fakeMailer) fxOpt {
	return func(d *admin.Deps, f *fx) {
		d.Mailer, d.AdminURL = m, "https://gw.example.test"
		wg := &sync.WaitGroup{}
		d.Background = wg.Go
		f.t.Cleanup(wg.Wait) // before the store closes
	}
}

// code is the authenticator code the app would show now, after moving the
// clock past the last one used.
func (f *fx) code(secret string) string {
	f.t.Helper()
	f.clock.Advance(time.Minute)
	c, err := auth.TOTPCode(secret, f.clock.Now())
	if err != nil {
		f.t.Fatal(err)
	}
	return c
}

// enrol turns two-step login on for the session's user.
func (f *fx) enrol(token, password string) (secret string, recovery []string) {
	f.t.Helper()
	r := f.as(token, "POST", apiBase+"/auth/two-step/setup", map[string]any{"password": password})
	f.must(r, 200)
	var setup struct{ Secret string }
	r.JSON(f.t, &setup)
	r = f.as(token, "POST", apiBase+"/auth/two-step/confirm", map[string]any{"code": f.code(setup.Secret)})
	f.must(r, 200)
	var codes struct {
		RecoveryCodes []string `json:"recovery_codes"`
	}
	r.JSON(f.t, &codes)
	return setup.Secret, codes.RecoveryCodes
}

func (f *fx) signInCode(email, password, code string) resp {
	f.t.Helper()
	return f.send(req{method: "POST", path: apiBase + "/auth/login",
		body: map[string]string{"email": email, "password": password, "code": code}})
}

func TestTwoStepLogin(t *testing.T) {
	f := newFx(t)
	other := f.newSession(f.adminID)
	secret, recovery := f.enrol(f.token, adminPassword)
	if len(recovery) != 10 {
		t.Fatalf("recovery codes = %d", len(recovery))
	}
	if r := f.as(other, "GET", apiBase+"/auth/me", nil); r.Code != 401 {
		t.Errorf("another session after enrolment = %d", r.Code)
	}

	// The password alone gives no session.
	r := f.signInCode(adminEmail, adminPassword, "")
	if r.Code != 401 || r.errCode(t) != "second_factor_required" || r.Header.Get("Set-Cookie") != "" || strings.Contains(string(r.Body), "token") {
		t.Fatalf("password only = %d %s", r.Code, r.Body)
	}
	if r := f.signInCode(adminEmail, adminPassword, "000000"); r.Code != 401 || r.errCode(t) != "invalid_code" {
		t.Errorf("wrong code = %d %s", r.Code, r.Body)
	}
	// A code works once.
	code := f.code(secret)
	f.must(f.signInCode(adminEmail, adminPassword, code), 200)
	if r := f.signInCode(adminEmail, adminPassword, code); r.Code != 401 || r.errCode(t) != "invalid_code" {
		t.Errorf("a code used twice = %d %s", r.Code, r.Body)
	}
	// So does a recovery code, however it is typed.
	f.must(f.signInCode(adminEmail, adminPassword, strings.ToUpper(recovery[0])), 200)
	if r := f.signInCode(adminEmail, adminPassword, recovery[0]); r.Code != 401 {
		t.Errorf("a recovery code used twice = %d", r.Code)
	}
	// A right code with a wrong password is still a wrong password.
	if r := f.signInCode(adminEmail, "not the password at all", f.code(secret)); r.Code != 401 || r.errCode(t) != "invalid_credentials" {
		t.Errorf("wrong password = %d %s", r.Code, r.Body)
	}

	// Nothing returns the secret or the codes again, and neither is stored or
	// logged readably.
	sec, err := f.st.GetUserSecurity(t.Context(), f.adminID)
	if err != nil {
		t.Fatal(err)
	}
	status := f.do("GET", apiBase+"/auth/two-step", nil)
	f.must(status, 200)
	for _, s := range []string{secret, recovery[1], strings.ReplaceAll(recovery[1], "-", "")} {
		for where, text := range map[string]string{"status": string(status.Body), "stored": sec.TOTPSecret, "logs": f.logs.String(),
			"users": string(f.do("GET", apiBase+"/users", nil).Body), "audit": string(f.do("GET", apiBase+"/audit?limit=100", nil).Body)} {
			if strings.Contains(text, s) {
				t.Errorf("%s holds a second-factor secret", where)
			}
		}
	}
}

func TestTwoStepTooManyWrongCodes(t *testing.T) {
	f := newFx(t)
	secret, recovery := f.enrol(f.token, adminPassword)
	for range store.MaxTOTPFailures {
		f.clock.Advance(time.Hour) // past the throttle
		f.signInCode(adminEmail, adminPassword, "000000")
	}
	f.clock.Advance(time.Hour)
	if r := f.signInCode(adminEmail, adminPassword, f.code(secret)); r.Code != 401 {
		t.Errorf("a right code after %d wrong ones = %d", store.MaxTOTPFailures, r.Code)
	}
	f.must(f.signInCode(adminEmail, adminPassword, recovery[0]), 200)
	f.must(f.signInCode(adminEmail, adminPassword, f.code(secret)), 200)
}

func TestRequireTwoStep(t *testing.T) {
	f := newFx(t)
	_, member := f.addUser("m@example.com", "member")
	put := func(on bool) resp {
		return f.do("PUT", apiBase+"/security/sign-in", map[string]any{"require_two_step": on})
	}
	// An admin cannot require what they have not set up.
	if r := put(true); r.Code != 409 {
		t.Fatalf("require without enrolment = %d %s", r.Code, r.Body)
	}
	f.enrol(f.token, adminPassword)
	f.must(put(true), 200)

	// The member can still sign in, and set it up, and nothing else.
	f.must(f.signInCode("m@example.com", userPassword, ""), 200)
	if r := f.as(member, "GET", apiBase+"/keys", nil); r.Code != 403 || r.errCode(t) != "two_step_required" {
		t.Errorf("without two-step = %d %s", r.Code, r.Body)
	}
	f.must(f.as(member, "GET", apiBase+"/auth/me", nil), 200)
	f.enrol(member, userPassword)
	f.must(f.as(member, "GET", apiBase+"/keys", nil), 200)
	if r := f.as(member, "POST", apiBase+"/auth/two-step/disable", map[string]any{"password": userPassword, "code": "000000"}); r.Code != 409 {
		t.Errorf("turning it off while required = %d %s", r.Code, r.Body)
	}
}

func TestCommonPasswordsAreRefusedAndOldOnesKeepWorking(t *testing.T) {
	f := newFx(t)
	r := f.do("POST", apiBase+"/users", map[string]any{"email": "c@example.com", "name": "C", "role": "member", "password": "password1234"})
	if r.Code != http.StatusBadRequest || !strings.Contains(string(r.Body), "too common") {
		t.Fatalf("password1234 = %d %s", r.Code, r.Body)
	}
	// A user who has it from before signs in as before.
	hash, err := f.hasher.Hash(t.Context(), secrets.NewSecret("password1234"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.CreateUser(t.Context(), store.User{OrgID: f.orgID, Email: "old@example.com", Name: "Old", Role: store.RoleMember,
		AuthSource: "local", PasswordHash: hash}); err != nil {
		t.Fatal(err)
	}
	f.must(f.signInCode("old@example.com", "password1234", ""), 200)
	// A restart with a common GW_ADMIN_PASSWORD still starts once there is an admin.
	if _, err := admin.Bootstrap(t.Context(), f.st, f.hasher, admin.BootstrapOptions{Email: adminEmail, Password: secrets.NewSecret("password1234")}); err != nil {
		t.Errorf("bootstrap on an existing admin: %v", err)
	}
}

func resetToken(t *testing.T, m fakeMailer) string {
	t.Helper()
	select {
	case msg := <-m.sent:
		_, rest, ok := strings.Cut(msg, "https://gw.example.test/reset-password#token=")
		if !ok {
			t.Fatalf("no link in %q", msg)
		}
		token, _, _ := strings.Cut(rest, "\r\n")
		return token
	case <-time.After(5 * time.Second):
		t.Fatal("no e-mail")
		return ""
	}
}

func TestPasswordReset(t *testing.T) {
	m := fakeMailer{make(chan string, 4)}
	f := newFx(t, withMail(m))
	secret, _ := f.enrol(f.token, adminPassword)
	const newPassword = "an entirely new long phrase"
	ask := func(email, from string) resp {
		return f.send(req{method: "POST", path: apiBase + "/auth/password-reset", remote: from, body: map[string]string{"email": email}})
	}
	use := func(token, password, from string) resp {
		return f.send(req{method: "POST", path: apiBase + "/auth/password-reset/confirm", remote: from,
			body: map[string]string{"token": token, "password": password}})
	}

	// The same answer whether or not the account exists.
	yes, no := ask(adminEmail, "198.51.100.1:1"), ask("nobody@example.com", "198.51.100.2:1")
	if yes.Code != 202 || no.Code != 202 || string(yes.Body) != string(no.Body) {
		t.Fatalf("known %d %q, unknown %d %q", yes.Code, yes.Body, no.Code, no.Body)
	}
	token := resetToken(t, m)

	// A refused password leaves the link usable.
	if r := use(token, "password1234", "198.51.100.3:1"); r.Code != 400 {
		t.Errorf("common password = %d", r.Code)
	}
	r := use(token, newPassword, "198.51.100.3:1")
	f.must(r, 204)
	if r.Header.Get("Set-Cookie") != "" {
		t.Error("a reset started a session")
	}
	// A used link fails.
	if r := use(token, newPassword+" again", "198.51.100.3:1"); r.Code != 400 || r.errCode(t) != "invalid_reset_link" {
		t.Errorf("used link = %d %s", r.Code, r.Body)
	}
	// Every session ended.
	if r := f.do("GET", apiBase+"/auth/me", nil); r.Code != 401 {
		t.Errorf("old session = %d", r.Code)
	}
	// Two-step login still applies.
	if r := f.signInCode(adminEmail, newPassword, ""); r.Code != 401 || r.errCode(t) != "second_factor_required" {
		t.Errorf("after reset = %d %s", r.Code, r.Body)
	}
	f.must(f.signInCode(adminEmail, newPassword, f.code(secret)), 200)

	// An old link fails.
	f.clock.Advance(time.Hour)
	f.must(ask(adminEmail, "198.51.100.4:1"), 202)
	old := resetToken(t, m)
	f.clock.Advance(31 * time.Minute)
	if r := use(old, newPassword+" again", "198.51.100.5:1"); r.Code != 400 {
		t.Errorf("old link = %d", r.Code)
	}

	// Its own limit, per address.
	var last resp
	for range 6 {
		last = ask("nobody@example.com", "198.51.100.9:1")
	}
	if last.Code != 429 {
		t.Errorf("sixth request = %d", last.Code)
	}
	if strings.Contains(f.logs.String(), old) || strings.Contains(f.logs.String(), token) {
		t.Error("a reset token was logged")
	}
}

func TestPasswordResetOffWithoutMail(t *testing.T) {
	f := newFx(t)
	r := f.send(req{method: "POST", path: apiBase + "/auth/password-reset", body: map[string]string{"email": adminEmail}})
	if r.Code != 409 || r.errCode(t) != "password_reset_off" {
		t.Errorf("reset without SMTP = %d %s", r.Code, r.Body)
	}
}

func TestResetUserTwoStepAndRecover(t *testing.T) {
	f := newFx(t)
	id, member := f.addUser("m@example.com", "member")
	f.enrol(member, userPassword)
	f.clock.Advance(time.Second)
	f.must(f.do("DELETE", apiBase+"/users/"+id+"/two-step", nil), 204)
	if r := f.as(member, "GET", apiBase+"/auth/me", nil); r.Code != 401 {
		t.Errorf("session after an admin reset = %d", r.Code)
	}
	f.must(f.signInCode("m@example.com", userPassword, ""), 200)
	if r := f.do("DELETE", apiBase+"/users/"+f.adminID+"/two-step", nil); r.Code != 400 {
		t.Errorf("own reset = %d", r.Code)
	}

	// The server command lets a locked-out admin back in.
	f.enrol(f.token, adminPassword)
	f.clock.Advance(time.Second)
	password, err := admin.RecoverAdmin(t.Context(), f.st, f.hasher, adminEmail, f.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if r := f.do("GET", apiBase+"/auth/me", nil); r.Code != 401 {
		t.Errorf("session after recovery = %d", r.Code)
	}
	f.clock.Advance(time.Second)
	f.must(f.signInCode(adminEmail, password.Reveal(), ""), 200)
	if _, err := admin.RecoverAdmin(t.Context(), f.st, f.hasher, "nobody@example.com", f.clock.Now()); err == nil {
		t.Error("recovering an unknown user worked")
	}
}

func TestTrustedProxyAndHSTS(t *testing.T) {
	proxies, err := clientaddr.Parse("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	f := newFx(t, func(d *admin.Deps, _ *fx) { d.Proxies = proxies })
	header := func(from string) resp {
		return f.send(req{method: "GET", path: apiBase + "/auth/options", remote: from,
			header: http.Header{"X-Forwarded-Proto": {"https"}}})
	}
	if header("10.1.1.1:1").Header.Get("Strict-Transport-Security") == "" {
		t.Error("no HSTS behind a trusted proxy that saw https")
	}
	if header("192.0.2.9:1").Header.Get("Strict-Transport-Security") != "" {
		t.Error("HSTS from an untrusted header")
	}
	for _, from := range []string{"10.1.1.1:1", "192.0.2.9:1"} {
		f.send(req{method: "POST", path: apiBase + "/auth/login", remote: from, header: http.Header{"X-Forwarded-For": {"203.0.113.7"}},
			body: map[string]string{"email": adminEmail, "password": adminPassword}})
	}
	seen := map[string]bool{}
	for _, e := range f.audit("?limit=50").Data {
		seen[e.IP] = true
	}
	if !seen["203.0.113.7"] || !seen["192.0.2.9"] {
		t.Errorf("audit addresses = %v", seen)
	}
}

// The admin API keeps working while traffic is stopped, and only an admin can
// switch it or resume a key.
func TestStopAndResumeNeedAnAdmin(t *testing.T) {
	f := newFx(t)
	_, member := f.addUser("m@example.com", "member")
	id, _ := f.mkKey("k")
	if r := f.do("POST", apiBase+"/traffic/stop", map[string]any{"confirm": "yes"}); r.Code != 400 {
		t.Errorf("unconfirmed stop = %d", r.Code)
	}
	if r := f.as(member, "POST", apiBase+"/traffic/stop", map[string]any{"confirm": "STOP"}); r.Code != 403 {
		t.Errorf("member stop = %d", r.Code)
	}
	r := f.do("POST", apiBase+"/traffic/stop", map[string]any{"confirm": "STOP"})
	f.must(r, 200)
	if strings.Contains(string(r.Body), `"stopped_at":null`) {
		t.Errorf("stop = %s", r.Body)
	}
	f.must(f.do("GET", apiBase+"/keys", nil), 200)
	f.must(f.do("POST", apiBase+"/traffic/start", map[string]any{"confirm": "START"}), 200)

	if _, err := f.st.PauseKey(t.Context(), id, "it looked stolen", f.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if r := f.as(member, "POST", apiBase+"/keys/"+id+"/resume", nil); r.Code != 403 {
		t.Errorf("member resume = %d", r.Code)
	}
	r = f.do("GET", apiBase+"/keys/"+id+"/protection", nil)
	f.must(r, 200)
	if !strings.Contains(string(r.Body), "it looked stolen") {
		t.Errorf("protection = %s", r.Body)
	}
	f.must(f.do("POST", apiBase+"/keys/"+id+"/resume", nil), 200)
	if r := f.do("POST", apiBase+"/keys/"+id+"/resume", nil); r.Code != 409 {
		t.Errorf("second resume = %d", r.Code)
	}
	// Turning auto-protect on needs the security checks that run it.
	if r := f.do("PUT", apiBase+"/protection", map[string]any{"mode": "on"}); r.Code != 409 {
		t.Errorf("on without checks = %d", r.Code)
	}
}
