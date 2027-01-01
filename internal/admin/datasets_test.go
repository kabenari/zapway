package admin_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/store"
)

type datasetBody struct {
	ID       string `json:"id"`
	Versions []struct {
		Number   int `json:"number"`
		RowCount int `json:"row_count"`
	} `json:"versions"`
}

// datasetFx is a team with one member, and a member of another team.
type datasetFx struct {
	*fx
	team, other           string
	memberTok, outsideTok string
}

func newDatasetFx(f *fx) datasetFx {
	t := f.t
	t.Helper()
	d := datasetFx{fx: f}
	d.team = f.must(f.do("POST", apiBase+"/teams", map[string]any{"slug": "alpha"}), 201)
	d.other = f.must(f.do("POST", apiBase+"/teams", map[string]any{"slug": "beta"}), 201)
	for _, m := range []struct {
		email, team string
		tok         *string
	}{{"in@example.test", d.team, &d.memberTok}, {"out@example.test", d.other, &d.outsideTok}} {
		u, err := f.st.CreateUser(t.Context(), store.User{OrgID: f.orgID, Email: m.email, Role: store.RoleMember, PasswordHash: "x"})
		if err != nil {
			t.Fatal(err)
		}
		f.must(f.do("POST", apiBase+"/teams/"+m.team+"/members", map[string]any{"user_id": u.ID}), 201)
		*m.tok = f.newSession(u.ID)
	}
	return d
}

func (d datasetFx) as(token, method, path string, body any) resp {
	return d.send(req{method: method, path: apiBase + path, token: token, body: body})
}

func csvDataset(team, content string) map[string]any {
	return map[string]any{"team_id": team, "name": "set", "format": "csv", "content": content}
}

// dbDump is every sealed or clear text column of the dataset tables.
func dbDump(f *fx) (versions []store.DatasetVersion) {
	versions, err := f.st.ListAllDatasetVersions(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	return versions
}

func TestDatasets(t *testing.T) {
	d := newDatasetFx(newFx(t))

	// A bad file is refused with the row and reason, and stores nothing.
	r := d.as(d.memberTok, "POST", "/datasets", csvDataset(d.team, "prompt,expected\nok,1\n,SECRET-TWO\n"))
	if r.Code != 400 || !strings.Contains(string(r.Body), "row 2: prompt is empty") || strings.Contains(string(r.Body), "SECRET") {
		t.Fatalf("bad file = %d %s", r.Code, r.Body)
	}
	if n := len(dbDump(d.fx)); n != 0 {
		t.Fatalf("a refused file stored %d versions", n)
	}
	// Size limits.
	d.must(d.as(d.memberTok, "POST", "/datasets", csvDataset(d.team, "prompt\n"+strings.Repeat("a\n", 1001))), 400)
	d.must(d.as(d.memberTok, "POST", "/datasets", csvDataset(d.team, strings.Repeat("a", 4<<20))), 413)
	// Only a team of the caller's.
	d.must(d.as(d.outsideTok, "POST", "/datasets", csvDataset(d.team, "prompt\nx\n")), 404)

	r = d.as(d.memberTok, "POST", "/datasets", csvDataset(d.team, "prompt,expected\nSECRET-PROMPT,SECRET-EXPECTED\n"))
	id := d.must(r, 201)
	base := "/datasets/" + id

	// Rows are sealed at rest.
	stored := dbDump(d.fx)
	if len(stored) != 1 || !strings.HasPrefix(stored[0].Rows, "v") || strings.Contains(stored[0].Rows, "SECRET") {
		t.Fatalf("stored %+v", stored)
	}

	// An edit makes a new version and leaves the old one as it was.
	edit := map[string]any{"base_version": 1, "format": "rows", "rows": []any{map[string]any{"prompt": "new"}, map[string]any{"prompt": "more"}}}
	r = d.as(d.memberTok, "POST", base+"/versions", edit)
	d.must(r, 201)
	var got datasetBody
	r.JSON(t, &got)
	if len(got.Versions) != 2 || got.Versions[1].RowCount != 2 {
		t.Fatalf("versions = %+v", got)
	}
	d.must(d.as(d.memberTok, "POST", base+"/versions", edit), 409) // stale base
	if r := d.as(d.memberTok, "GET", base+"/versions/1", nil); !strings.Contains(string(r.Body), "SECRET-PROMPT") {
		t.Fatalf("version 1 = %d %s", r.Code, r.Body)
	}
	if after := dbDump(d.fx); after[0].Rows != stored[0].Rows {
		t.Error("version 1 was rewritten")
	}

	// Another team cannot see it, by any route; nor can a viewer.
	for _, c := range []struct {
		method, path string
		body         any
	}{{"GET", base, nil}, {"GET", base + "/versions/1", nil}, {"POST", base + "/versions", edit}, {"DELETE", base, nil}} {
		d.must(d.as(d.outsideTok, c.method, c.path, c.body), http.StatusNotFound)
	}
	if r := d.as(d.outsideTok, "GET", "/datasets", nil); string(r.Body) != "{\"data\":[]}\n" {
		t.Errorf("another team lists %s", r.Body)
	}
	viewer, err := d.st.CreateUser(t.Context(), store.User{OrgID: d.orgID, Email: "v@example.test", Role: store.RoleViewer, PasswordHash: "x"})
	if err != nil {
		t.Fatal(err)
	}
	d.must(d.as(d.newSession(viewer.ID), "GET", base+"/versions/1", nil), 403)

	// A team that keeps no data stores nothing more.
	d.must(d.as(d.token, "PUT", "/teams/"+d.team+"/policy", map[string]any{"zero_retention": true}), 200)
	r = d.as(d.memberTok, "POST", base+"/versions", map[string]any{"base_version": 2, "format": "rows", "rows": []any{map[string]any{"prompt": "x"}}})
	if r.Code != 403 || !strings.Contains(string(r.Body), "zero_retention") {
		t.Errorf("zero retention edit = %d %s", r.Code, r.Body)
	}

	// A team with datasets is not deleted from under them.
	d.must(d.as(d.token, "DELETE", "/teams/"+d.team, nil), 409)

	// Nothing of a row reaches the log or the audit trail.
	audit := d.as(d.token, "GET", "/audit", nil)
	if !strings.Contains(string(audit.Body), "dataset.create") {
		t.Errorf("no audit event: %s", audit.Body)
	}
	if strings.Contains(string(audit.Body), "SECRET") || strings.Contains(d.logs.String(), "SECRET") {
		t.Error("row text in the audit trail or the log")
	}

	// Deleted means gone.
	d.must(d.as(d.memberTok, "DELETE", base, nil), 204)
	if left := dbDump(d.fx); len(left) != 0 {
		t.Errorf("%d versions left after delete", len(left))
	}
	d.must(d.as(d.memberTok, "GET", base, nil), 404)
}

func TestDatasetLimitsAndMasterKey(t *testing.T) {
	d := newDatasetFx(newFx(t))
	id := d.must(d.as(d.token, "POST", "/datasets", csvDataset(d.team, "prompt\nx\n")), 201)
	for v := 1; v < 50; v++ {
		d.must(d.as(d.token, "POST", "/datasets/"+id+"/versions", map[string]any{"base_version": v, "format": "csv", "content": "prompt\nx\n"}), 201)
	}
	d.must(d.as(d.token, "POST", "/datasets/"+id+"/versions", map[string]any{"base_version": 50, "format": "csv", "content": "prompt\nx\n"}), 400)

	n := newDatasetFx(newFx(t, withoutCipher()))
	r := n.as(n.token, "POST", "/datasets", csvDataset(n.team, "prompt\nx\n"))
	if r.Code != 409 || !strings.Contains(string(r.Body), "master_key_not_configured") {
		t.Errorf("without a master key = %d %s", r.Code, r.Body)
	}
}
