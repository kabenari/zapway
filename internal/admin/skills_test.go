package admin_test

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/skills"
	"github.com/zapway/zapway/internal/store"
)

type skillBody struct {
	ID       string `json:"id"`
	Versions []struct {
		Number int    `json:"number"`
		Status string `json:"status"`
		Files  []struct {
			Path   string `json:"path"`
			NotRun bool   `json:"not_run"`
		} `json:"files"`
	} `json:"versions"`
}

const triageMD = "---\nname: triage\ndescription: Sorts errors.\nallowed-tools: usage.read\n---\nINSTRUCTION-BODY\n"

func TestSkillsLibrary(t *testing.T) {
	var sent syncBuf
	p := newPgFx(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(&sent, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"three"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`)
	})
	author, err := p.st.CreateUser(t.Context(), store.User{OrgID: p.orgID, Email: "m@example.test", Role: store.RoleMember, PasswordHash: "x"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := p.st.CreateUser(t.Context(), store.User{OrgID: p.orgID, Email: "o@example.test", Role: store.RoleMember, PasswordHash: "x"})
	if err != nil {
		t.Fatal(err)
	}
	ownKey := p.must(p.do("POST", apiBase+"/keys", keyBody("mine", map[string]any{"user_id": author.ID})), 201)
	p.publish()
	mTok, oTok := p.newSession(author.ID), p.newSession(other.ID)
	as := func(token, method, path string, body any) resp {
		return p.send(req{method: method, path: apiBase + path, token: token, body: body})
	}

	files := []skills.File{
		{Path: "SKILL.md", Data: []byte(triageMD)},
		{Path: "assets/blob.bin", Data: []byte{0, 1, 255}},
		{Path: "scripts/run.sh", Data: []byte("#!/bin/sh\necho SCRIPT-BODY\n"), Executable: true},
	}
	archive, err := skills.WriteZip("triage", files)
	if err != nil {
		t.Fatal(err)
	}
	r := as(mTok, "POST", "/skill-imports", map[string]any{"archive": archive})
	id := p.must(r, 201)
	var got skillBody
	r.JSON(t, &got)
	if len(got.Versions) != 1 || got.Versions[0].Status != "draft" || len(got.Versions[0].Files) != 3 || !got.Versions[0].Files[2].NotRun {
		t.Fatalf("imported %+v", got)
	}
	base := "/skills/" + id + "/versions/"

	// Exported again it is unchanged: same names, bytes and modes.
	out := as(mTok, "GET", base+"1/export", nil)
	p.must(out, 200)
	back, _, err := skills.ReadZip(out.Body)
	if err != nil || !reflect.DeepEqual(back, files) {
		t.Fatalf("export differs: %v", err)
	}

	// Unapproved: only the author, on their own key.
	test := func(token, key string, version string) resp {
		return as(token, "POST", base+version+"/test", map[string]any{"key_id": key, "model": "pg/a", "input": "go"})
	}
	p.must(test(oTok, ownKey, "1"), 404)
	p.must(test(p.token, p.keyID, "1"), 403) // an admin is not the author
	p.must(test(mTok, p.keyID, "1"), 404)    // not the author's key
	if r := test(mTok, ownKey, "1"); r.Code != 200 || !strings.Contains(string(r.Body), `"output":"three"`) {
		t.Fatalf("test run = %d %s", r.Code, r.Body)
	}
	if !strings.Contains(sent.String(), "INSTRUCTION-BODY") || strings.Contains(sent.String(), "SCRIPT-BODY") {
		t.Errorf("upstream got %q", sent.String())
	}
	p.must(as(oTok, "GET", "/skills/"+id, nil), 404)
	p.must(as(oTok, "GET", base+"1/export", nil), 404)
	if l := as(oTok, "GET", "/skills", nil); strings.Contains(string(l.Body), "triage") {
		t.Errorf("another member sees a draft: %s", l.Body)
	}

	// Approval needs a submit and an admin.
	p.must(as(p.token, "POST", base+"1/approve", nil), 409)
	p.must(as(oTok, "POST", base+"1/submit", nil), 404)
	p.must(as(mTok, "POST", base+"1/submit", nil), 200)
	p.must(as(mTok, "POST", base+"1/approve", nil), 403)
	p.must(as(p.token, "POST", base+"1/approve", nil), 200)
	p.must(as(oTok, "GET", "/skills/"+id, nil), 200)

	// Editing an approved skill makes a draft that needs approval again, and
	// the other files stay.
	r = as(mTok, "POST", "/skills/"+id+"/versions", map[string]any{"skill_md": strings.Replace(triageMD, "Sorts", "Ranks", 1)})
	p.must(r, 201)
	r.JSON(t, &got)
	if len(got.Versions) != 2 || got.Versions[0].Status != "approved" || got.Versions[1].Status != "draft" || len(got.Versions[1].Files) != 3 {
		t.Fatalf("edited %+v", got)
	}
	var seen skillBody
	as(oTok, "GET", "/skills/"+id, nil).JSON(t, &seen)
	if len(seen.Versions) != 1 {
		t.Errorf("another member sees %d versions, want the approved one", len(seen.Versions))
	}
	p.must(test(oTok, p.keyID, "2"), 404)
	p.must(as(oTok, "POST", "/skills/"+id+"/versions", map[string]any{"skill_md": triageMD}), 404)
	p.must(as(oTok, "POST", "/skills", map[string]any{"skill_md": triageMD}), 409)
	p.must(as(mTok, "DELETE", "/skills/"+id, nil), 403)

	// Withdrawing the approval hides it again.
	p.must(as(p.token, "POST", base+"1/reject", map[string]any{"note": "no"}), 200)
	p.must(as(oTok, "GET", "/skills/"+id, nil), 404)

	// Hostile and oversized archives are refused.
	var evil bytes.Buffer
	zw := zip.NewWriter(&evil)
	for _, n := range []string{"SKILL.md", "../../outside"} {
		w, err := zw.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(triageMD))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	p.must(as(mTok, "POST", "/skill-imports", map[string]any{"archive": evil.Bytes()}), 400)
	p.must(as(mTok, "POST", "/skill-imports", map[string]any{"archive": make([]byte, skills.MaxArchive+1)}), 400)
	p.must(as(mTok, "POST", "/skill-imports", map[string]any{"archive": make([]byte, 4<<20)}), 413)
}
