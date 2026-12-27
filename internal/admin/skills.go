package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/skills"
	"github.com/zapway/zapway/internal/store"
)

// Skills library (WI-67). A skill is untrusted data: it is stored, shown,
// exported and, on request, its instructions are sent to a model. Nothing in it
// is run. A version is immutable; only an approved one is shared, and an
// unapproved one is tested by its author on their own key only.

const (
	maxSkillVersions = 100
	maxSkillsPerUser = 200
	// maxSkillUpload holds the base64 of the largest archive.
	maxSkillUpload = 3 << 20
)

type skillSummaryDTO struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	OwnerID     string `json:"owner_id"`
	Description string `json:"description"`
	// ApprovedVersion is the version the organisation shares; 0 = none.
	ApprovedVersion int    `json:"approved_version"`
	LatestVersion   int    `json:"latest_version"`
	LatestStatus    string `json:"latest_status"`
}

type skillFileDTO struct {
	Path string `json:"path"`
	Size int    `json:"size"`
	// NotRun marks a script: it is kept and never run.
	NotRun bool `json:"not_run"`
}

type skillVersionDTO struct {
	Number       int            `json:"number"`
	AuthorID     string         `json:"author_id"`
	Status       string         `json:"status"`
	Note         string         `json:"note"`
	Description  string         `json:"description"`
	AllowedTools []string       `json:"allowed_tools"`
	SkillMD      string         `json:"skill_md"`
	Files        []skillFileDTO `json:"files"`
	CreatedAt    time.Time      `json:"created_at"`
}

type skillDTO struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	OwnerID  string            `json:"owner_id"`
	Versions []skillVersionDTO `json:"versions"`
}

func skillFiles(v store.SkillVersion) ([]skills.File, error) {
	var files []skills.File
	if err := json.Unmarshal([]byte(v.Files), &files); err != nil {
		return nil, errors.New("admin: stored skill files do not decode")
	}
	return files, nil
}

func toSkillVersionDTO(v store.SkillVersion) (skillVersionDTO, error) {
	files, err := skillFiles(v)
	if err != nil {
		return skillVersionDTO{}, err
	}
	d := skillVersionDTO{Number: v.Number, AuthorID: v.AuthorID, Status: string(v.Status), Note: v.Note,
		Description: v.Description, AllowedTools: strings.Fields(v.AllowedTools), Files: []skillFileDTO{}, CreatedAt: v.CreatedAt}
	for _, f := range files {
		if f.Path == skills.SkillFile {
			d.SkillMD = string(f.Data)
		}
		d.Files = append(d.Files, skillFileDTO{Path: f.Path, Size: len(f.Data), NotRun: skills.IsScript(f.Path)})
	}
	return d, nil
}

// seesVersion: admins see every version, authors their own, and everyone the
// approved ones.
func seesVersion(u store.User, v store.SkillVersion) bool {
	return u.Role == store.RoleAdmin || v.AuthorID == u.ID || v.Status == store.SkillApproved
}

func (a *api) orgSkill(ctx context.Context, st store.Store, id string) (store.Skill, error) {
	s, err := st.GetSkill(ctx, id)
	if err != nil {
		return store.Skill{}, mapStoreError(opRead, err)
	}
	if s.OrgID != principalFrom(ctx).User.OrgID {
		return store.Skill{}, notFound()
	}
	return s, nil
}

// skillVersion finds the {version} of the {id} skill the caller may see.
func (a *api) skillVersion(r *http.Request, st store.Store) (store.Skill, store.SkillVersion, error) {
	ctx := r.Context()
	s, err := a.orgSkill(ctx, st, r.PathValue("id"))
	if err != nil {
		return s, store.SkillVersion{}, err
	}
	n, err := strconv.Atoi(r.PathValue("version"))
	if err != nil || n < 1 {
		return s, store.SkillVersion{}, notFound()
	}
	v, err := st.GetSkillVersion(ctx, s.ID, n)
	if err != nil {
		return s, v, mapStoreError(opRead, err)
	}
	if !seesVersion(principalFrom(ctx).User, v) {
		return s, store.SkillVersion{}, notFound()
	}
	return s, v, nil
}

func (a *api) listSkills(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	u := principalFrom(ctx).User
	all, err := a.st.ListSkills(ctx, u.OrgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	versions, err := a.st.ListOrgSkillVersions(ctx, u.OrgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	seen := map[string]*skillSummaryDTO{}
	for _, v := range versions {
		if !seesVersion(u, v) {
			continue
		}
		d := seen[v.SkillID]
		if d == nil {
			d = &skillSummaryDTO{ID: v.SkillID}
			seen[v.SkillID] = d
		}
		// Ascending: the description is the approved version's once there is one.
		d.LatestVersion, d.LatestStatus = v.Number, string(v.Status)
		if v.Status == store.SkillApproved {
			d.ApprovedVersion, d.Description = v.Number, v.Description
		} else if d.ApprovedVersion == 0 {
			d.Description = v.Description
		}
	}
	items := []skillSummaryDTO{}
	for _, s := range all {
		if d := seen[s.ID]; d != nil {
			d.Name, d.OwnerID = s.Name, s.OwnerID
			items = append(items, *d)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": items})
	return nil
}

func (a *api) writeSkill(w http.ResponseWriter, r *http.Request, status int, s store.Skill) error {
	ctx := r.Context()
	versions, err := a.st.ListSkillVersions(ctx, s.ID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	d := skillDTO{ID: s.ID, Name: s.Name, OwnerID: s.OwnerID, Versions: []skillVersionDTO{}}
	for _, v := range versions {
		if !seesVersion(principalFrom(ctx).User, v) {
			continue
		}
		dto, err := toSkillVersionDTO(v)
		if err != nil {
			return err
		}
		d.Versions = append(d.Versions, dto)
	}
	if len(d.Versions) == 0 {
		return notFound()
	}
	writeJSON(w, status, d)
	return nil
}

func (a *api) getSkill(w http.ResponseWriter, r *http.Request) error {
	s, err := a.orgSkill(r.Context(), a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	return a.writeSkill(w, r, http.StatusOK, s)
}

func newSkillVersion(u store.User, skillID string, number int, files []skills.File, m skills.Manifest) (store.SkillVersion, error) {
	b, err := json.Marshal(files)
	if err != nil {
		return store.SkillVersion{}, err
	}
	return store.SkillVersion{SkillID: skillID, Number: number, AuthorID: u.ID, Description: m.Description,
		AllowedTools: strings.Join(m.AllowedTools, " "), Files: string(b), Status: store.SkillDraft}, nil
}

// addVersion appends a draft to a skill the caller may edit. Approved versions
// are never changed, so an edit needs approval again.
func (a *api) addVersion(ctx context.Context, tx store.Store, s store.Skill, files []skills.File, m skills.Manifest) error {
	u := principalFrom(ctx).User
	if u.Role != store.RoleAdmin && s.OwnerID != u.ID {
		return apiError{Status: http.StatusConflict, Code: "skill_name_taken", Message: "another user's skill has this name"}
	}
	if m.Name != s.Name {
		return badRequest("a version cannot rename the skill")
	}
	versions, err := tx.ListSkillVersions(ctx, s.ID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	next := 1
	if len(versions) > 0 {
		next = versions[len(versions)-1].Number + 1
	}
	if len(versions) >= maxSkillVersions {
		return badRequest("a skill holds at most 100 versions")
	}
	v, err := newSkillVersion(u, s.ID, next, files, m)
	if err != nil {
		return err
	}
	if err := tx.CreateSkillVersion(ctx, v); err != nil {
		return mapStoreError(opWrite, err)
	}
	return nil
}

// saveSkill creates the skill m names, or adds a version to the caller's own
// skill of that name when mayAppend is set.
func (a *api) saveSkill(ctx context.Context, files []skills.File, m skills.Manifest, mayAppend bool) (store.Skill, error) {
	u := principalFrom(ctx).User
	var out store.Skill
	err := a.st.InTx(ctx, func(tx store.Store) error {
		all, err := tx.ListSkills(ctx, u.OrgID)
		if err != nil {
			return mapStoreError(opRead, err)
		}
		if i := slices.IndexFunc(all, func(s store.Skill) bool { return s.Name == m.Name }); i >= 0 {
			out = all[i]
			if !mayAppend || out.OwnerID != u.ID {
				return apiError{Status: http.StatusConflict, Code: "skill_name_taken", Message: "a skill has this name"}
			}
			return a.addVersion(ctx, tx, out, files, m)
		}
		own := 0
		for _, s := range all {
			if s.OwnerID == u.ID {
				own++
			}
		}
		if own >= maxSkillsPerUser {
			return badRequest("a user owns at most 200 skills")
		}
		if out, err = tx.CreateSkill(ctx, store.Skill{OrgID: u.OrgID, Name: m.Name, OwnerID: u.ID}); err != nil {
			return mapStoreError(opWrite, err)
		}
		return a.addVersion(ctx, tx, out, files, m)
	})
	return out, err
}

func skillError(err error) error {
	if errors.Is(err, skills.ErrInvalid) {
		return badRequest(err.Error())
	}
	return err
}

type skillTextRequest struct {
	SkillMD string `json:"skill_md"`
}

func (a *api) createSkill(w http.ResponseWriter, r *http.Request) error {
	var req skillTextRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	files := []skills.File{{Path: skills.SkillFile, Data: []byte(req.SkillMD)}}
	m, err := skills.Check(files)
	if err != nil {
		return skillError(err)
	}
	s, err := a.saveSkill(r.Context(), files, m, false)
	if err != nil {
		return err
	}
	return a.writeSkill(w, r, http.StatusCreated, s)
}

func (a *api) importSkill(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Archive []byte `json:"archive"` // base64 of the zip
	}
	if err := decodeJSON(w, r, max(a.maxBody, maxSkillUpload), &req); err != nil {
		return err
	}
	files, m, err := skills.ReadZip(req.Archive)
	if err != nil {
		return skillError(err)
	}
	s, err := a.saveSkill(r.Context(), files, m, true)
	if err != nil {
		return err
	}
	return a.writeSkill(w, r, http.StatusCreated, s)
}

// createSkillVersion replaces SKILL.md and keeps the other files of the latest
// version the caller sees.
func (a *api) createSkillVersion(w http.ResponseWriter, r *http.Request) error {
	var req skillTextRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	ctx := r.Context()
	u := principalFrom(ctx).User
	var s store.Skill
	err := a.st.InTx(ctx, func(tx store.Store) error {
		var err error
		if s, err = a.orgSkill(ctx, tx, r.PathValue("id")); err != nil {
			return err
		}
		if u.Role != store.RoleAdmin && s.OwnerID != u.ID {
			return notFound()
		}
		versions, err := tx.ListSkillVersions(ctx, s.ID)
		if err != nil || len(versions) == 0 {
			return mapStoreError(opRead, errors.Join(err, store.ErrNotFound))
		}
		files, err := skillFiles(versions[len(versions)-1])
		if err != nil {
			return err
		}
		files = slices.DeleteFunc(files, func(f skills.File) bool { return f.Path == skills.SkillFile })
		files = append(files, skills.File{Path: skills.SkillFile, Data: []byte(req.SkillMD)})
		slices.SortFunc(files, func(x, y skills.File) int { return strings.Compare(x.Path, y.Path) })
		m, err := skills.Check(files)
		if err != nil {
			return skillError(err)
		}
		return a.addVersion(ctx, tx, s, files, m)
	})
	if err != nil {
		return err
	}
	return a.writeSkill(w, r, http.StatusCreated, s)
}

func (a *api) deleteSkill(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	u := principalFrom(ctx).User
	err := a.st.InTx(ctx, func(tx store.Store) error {
		s, err := a.orgSkill(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		if u.Role != store.RoleAdmin {
			if s.OwnerID != u.ID {
				return notFound()
			}
			versions, err := tx.ListSkillVersions(ctx, s.ID)
			if err != nil {
				return mapStoreError(opRead, err)
			}
			if slices.ContainsFunc(versions, func(v store.SkillVersion) bool { return v.Status == store.SkillApproved }) {
				return forbidden("only an administrator may delete a shared skill")
			}
		}
		if err := tx.DeleteSkill(ctx, s.ID); err != nil {
			return mapStoreError(opDelete, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// moveSkillVersion changes a version's state when it is in one of from.
func (a *api) moveSkillVersion(w http.ResponseWriter, r *http.Request, to store.SkillStatus, note string, mayMove func(store.User, store.SkillVersion) error, from ...store.SkillStatus) error {
	ctx := r.Context()
	u := principalFrom(ctx).User
	var s store.Skill
	err := a.st.InTx(ctx, func(tx store.Store) error {
		var v store.SkillVersion
		var err error
		if s, v, err = a.skillVersion(r, tx); err != nil {
			return err
		}
		if err := mayMove(u, v); err != nil {
			return err
		}
		was := v.Status
		if !slices.Contains(from, was) {
			return apiError{Status: http.StatusConflict, Code: "skill_state", Message: "the version is " + string(was)}
		}
		v.Status, v.Note = to, note
		if to != store.SkillPending {
			v.DecidedBy, v.DecidedAt = u.ID, a.now()
		}
		ok, err := tx.SetSkillVersionStatus(ctx, v, was)
		if err != nil {
			return mapStoreError(opWrite, err)
		}
		if !ok {
			return apiError{Status: http.StatusConflict, Code: "skill_state", Message: "the version changed; try again"}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return a.writeSkill(w, r, http.StatusOK, s)
}

func authorOnly(u store.User, v store.SkillVersion) error {
	if v.AuthorID != u.ID {
		return forbidden("only the author may submit a version")
	}
	return nil
}

func anyAdmin(store.User, store.SkillVersion) error { return nil } // the route is admin only

func (a *api) submitSkillVersion(w http.ResponseWriter, r *http.Request) error {
	return a.moveSkillVersion(w, r, store.SkillPending, "", authorOnly, store.SkillDraft, store.SkillRejected)
}

// approveSkillVersion shares a submitted version. An administrator may approve
// their own, so an organisation with one administrator can share skills.
func (a *api) approveSkillVersion(w http.ResponseWriter, r *http.Request) error {
	return a.moveSkillVersion(w, r, store.SkillApproved, "", anyAdmin, store.SkillPending)
}

// rejectSkillVersion refuses a submitted version or withdraws an approval.
func (a *api) rejectSkillVersion(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Note string `json:"note"`
	}
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if err := checkText("note", req.Note, false); err != nil {
		return err
	}
	return a.moveSkillVersion(w, r, store.SkillRejected, req.Note, anyAdmin, store.SkillPending, store.SkillApproved)
}

func (a *api) exportSkillVersion(w http.ResponseWriter, r *http.Request) error {
	s, v, err := a.skillVersion(r, a.st)
	if err != nil {
		return err
	}
	files, err := skillFiles(v)
	if err != nil {
		return err
	}
	b, err := skills.WriteZip(s.Name, files)
	if err != nil {
		return err
	}
	// The name is checked: a-z, 0-9 and hyphens.
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+s.Name+`.zip"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
	return nil
}

type skillTestDTO struct {
	Output string          `json:"output"`
	Trace  playgroundTrace `json:"trace"`
}

// testSkillVersion sends the version's instructions and one input to a model,
// as a key. No tool is offered and no file is run. The call is an ordinary one
// of that key: what is logged of it follows the key's settings. An unapproved
// version is its author's alone, on their own key.
func (a *api) testSkillVersion(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		KeyID string `json:"key_id"`
		Model string `json:"model"`
		Input string `json:"input"`
	}
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.KeyID == "" || req.Model == "" || req.Input == "" {
		return badRequest("key_id, model and input are required")
	}
	ctx := r.Context()
	u := principalFrom(ctx).User
	s, v, err := a.skillVersion(r, a.st)
	if err != nil {
		return err
	}
	k, err := a.orgKey(ctx, a.st, req.KeyID)
	if err != nil {
		return err
	}
	if v.Status != store.SkillApproved && (v.AuthorID != u.ID || k.UserID == nil || *k.UserID != u.ID) {
		return forbidden("an unapproved version is tested by its author on their own key")
	}
	if err := a.mayRunAs(ctx, k.ID, ""); err != nil {
		return err
	}
	files, err := skillFiles(v)
	if err != nil {
		return err
	}
	m, err := skills.Check(files)
	if err != nil {
		return skillError(err)
	}
	body, err := json.Marshal(map[string]any{"model": req.Model, "messages": []map[string]string{
		{"role": "system", "content": m.Body}, {"role": "user", "content": req.Input},
	}})
	if err != nil {
		return err
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(modelTestTimeout + 10*time.Second))
	ctx, cancel := context.WithTimeout(ctx, modelTestTimeout)
	defer cancel()
	out := &bufferedResponse{header: http.Header{}, status: http.StatusOK}
	ev, err := a.playground.RunAsKey(ctx, out, dataplane.JobRequest{Endpoint: "/v1/chat/completions", KeyID: k.ID,
		TraceID: traceIDFrom(ctx), Header: http.Header{"Content-Type": {"application/json"}}, Body: body, Timeout: modelTestTimeout})
	if err != nil {
		return err
	}
	a.log.Info("skill test", "trace_id", ev.TraceID, "user_id", u.ID, "skill_id", s.ID, "version", v.Number,
		"key_id", k.ID, "outcome", string(ev.Outcome))
	if out.status != http.StatusOK {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(out.status)
		_, _ = w.Write(out.body.Bytes())
		return nil
	}
	var reply struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	res := skillTestDTO{Trace: toPlaygroundTrace(ev)}
	if json.Unmarshal(out.body.Bytes(), &reply) == nil && len(reply.Choices) > 0 {
		res.Output = reply.Choices[0].Message.Content
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}
