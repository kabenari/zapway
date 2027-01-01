package admin

// Default skills (WI-71). They are added to the library by an administrator as
// approved versions, and run nowhere until attached to a key or started.

import (
	"context"
	"net/http"

	"github.com/zapway/zapway/internal/skills"
	"github.com/zapway/zapway/internal/store"
)

type defaultSkillDTO struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	SkillMD     string `json:"skill_md"`
	// SkillID is the library's skill of this name, "" when there is none.
	SkillID string `json:"skill_id"`
}

func (a *api) listDefaultSkills(w http.ResponseWriter, r *http.Request) error {
	names, err := a.skillNames(r.Context())
	if err != nil {
		return err
	}
	out := []defaultSkillDTO{}
	for _, text := range skills.Defaults {
		m, err := skills.Parse([]byte(text))
		if err != nil {
			return err
		}
		d := defaultSkillDTO{Name: m.Name, Description: m.Description, SkillMD: text}
		for id, name := range names {
			if name == m.Name {
				d.SkillID = id
			}
		}
		out = append(out, d)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
	return nil
}

// defaultSkill finds a shipped skill by name.
func defaultSkill(name string) ([]skills.File, skills.Manifest, error) {
	for _, text := range skills.Defaults {
		files := []skills.File{{Path: "SKILL.md", Data: []byte(text)}}
		m, err := skills.Check(files)
		if err != nil {
			return nil, m, err
		}
		if m.Name == name {
			return files, m, nil
		}
	}
	return nil, skills.Manifest{}, notFound()
}

func (a *api) addDefaultSkill(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	files, m, err := defaultSkill(r.PathValue("name"))
	if err != nil {
		return err
	}
	s, err := a.saveSkill(ctx, files, m, false)
	if err != nil {
		return err
	}
	if err := a.approveShipped(ctx, s.ID); err != nil {
		return err
	}
	return a.writeSkill(w, r, http.StatusCreated, s)
}

// approveShipped approves the first version of a skill just added from the
// gateway's own text.
func (a *api) approveShipped(ctx context.Context, skillID string) error {
	v, err := a.st.GetSkillVersion(ctx, skillID, 1)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	was := v.Status
	v.Status, v.DecidedBy, v.DecidedAt = store.SkillApproved, principalFrom(ctx).User.ID, a.now()
	if _, err := a.st.SetSkillVersionStatus(ctx, v, was); err != nil {
		return mapStoreError(opWrite, err)
	}
	return nil
}
