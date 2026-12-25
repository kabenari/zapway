package admin_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/postgres"
	"github.com/zapway/zapway/internal/store/postgres/pgtest"
)

// The in-process mutex of one gateway cannot see the other, so two replicas
// that each demote the other's admin rely on the store's write lock.
func TestLastAdminAcrossReplicas(t *testing.T) {
	dsn := pgtest.DSN(t)
	hasher := auth.NewHasher(auth.HasherOptions{Iterations: 1_000})

	type replica struct {
		st       *postgres.Store
		sessions *auth.Sessions
		h        http.Handler
	}
	var reps [2]replica
	for i := range reps {
		st, err := postgres.Open(t.Context(), postgres.Options{DSN: dsn})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		sessions := auth.NewSessions(auth.SessionOptions{})
		reps[i] = replica{st: st, sessions: sessions,
			h: admin.NewHandler(admin.Deps{Store: st, Sessions: sessions, Hasher: hasher})}
	}
	st := reps[0].st
	res, err := admin.Bootstrap(t.Context(), st, hasher, admin.BootstrapOptions{Email: adminEmail, Password: secrets.NewSecret(adminPassword)})
	if err != nil {
		t.Fatal(err)
	}
	first, err := st.GetUser(t.Context(), res.UserID)
	if err != nil {
		t.Fatal(err)
	}
	second := first
	second.ID, second.Email = "", "second@example.com"
	if second, err = st.CreateUser(t.Context(), second); err != nil {
		t.Fatal(err)
	}
	ids := [2]string{first.ID, second.ID}

	for round := range 25 {
		for _, id := range ids {
			u, err := st.GetUser(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			u.Role = store.RoleAdmin
			if _, err := st.UpdateUser(t.Context(), u); err != nil {
				t.Fatal(err)
			}
		}
		var (
			wg    sync.WaitGroup
			codes [2]int
		)
		start := make(chan struct{})
		for i := range reps {
			token, _ := reps[i].sessions.Create(ids[i], res.OrgID)
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/api/v1/users/"+ids[1-i], strings.NewReader(`{"role":"viewer"}`))
			r.Header.Set("Authorization", "Bearer "+token)
			r.Header.Set("Content-Type", "application/json")
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				w := httptest.NewRecorder()
				reps[i].h.ServeHTTP(w, r)
				codes[i] = w.Code
			}()
		}
		close(start)
		wg.Wait()

		users, err := st.ListUsers(t.Context(), res.OrgID)
		if err != nil {
			t.Fatal(err)
		}
		admins := 0
		for _, u := range users {
			if u.Role == store.RoleAdmin {
				admins++
			}
		}
		// The loser is refused as the last admin (409), or as a viewer (403)
		// when it authenticated after the winner committed.
		if admins != 1 {
			t.Fatalf("round %d: %d admins left, codes %v", round, admins, codes)
		}
	}
}
