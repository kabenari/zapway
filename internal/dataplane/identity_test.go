package dataplane

import "testing"

// Identity on the data plane is the virtual key alone. Headers that claim a
// user, team, org or role change neither who is charged nor who gets in (WI-27).
func TestForgedIdentityHeadersIgnored(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	srv := e.server()
	forged := []string{
		"X-User-Id", "usr_forged", "X-Forwarded-User", "usr_forged", "X-Auth-Request-Email", "boss@example.test",
		"X-Gw-User", "usr_forged", "X-Team-Id", "team_forged", "X-Gw-Team", "team_forged",
		"X-Org-Id", e.otherOrgID, "X-Gw-Key-Id", "key_forged", "X-Role", "admin",
	}

	resp := e.do(srv, chatBody("mock/gpt-test", ""), forged...)
	readAll(t, resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	ev := e.events.next(t)
	if ev.OrgID != e.orgID || ev.KeyID != e.keyID || ev.UserID != e.userID || ev.TeamID != e.teamID {
		t.Errorf("attribution = org %q key %q user %q team %q, want the key's own", ev.OrgID, ev.KeyID, ev.UserID, ev.TeamID)
	}

	resp = e.doCtx(t.Context(), srv, "", chatBody("mock/gpt-test", ""), forged...)
	readAll(t, resp.Body)
	if resp.StatusCode != 401 {
		t.Errorf("headers without a key = %d, want 401", resp.StatusCode)
	}
}
