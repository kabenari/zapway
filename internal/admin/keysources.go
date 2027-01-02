package admin

import (
	"net/http"

	"github.com/zapway/zapway/internal/clientaddr"
)

const maxKeySources = 32

type keySources struct {
	// Sources are the IPs and CIDRs the key may be used from; empty allows any.
	Sources []string `json:"sources"`
}

func (a *api) getKeySources(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	k, err := a.orgKey(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	all, err := a.st.ListKeySources(ctx)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	writeJSON(w, http.StatusOK, keySources{Sources: append([]string{}, all[k.ID]...)})
	return nil
}

func (a *api) putKeySources(w http.ResponseWriter, r *http.Request) error {
	var req keySources
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.Sources == nil {
		return badRequest("sources is required: [] allows any address")
	}
	if len(req.Sources) > maxKeySources {
		return badRequest("a key may have at most 32 sources")
	}
	nets, err := clientaddr.ParsePrefixes(req.Sources)
	if err != nil {
		return badRequest("sources: " + err.Error())
	}
	ctx := r.Context()
	k, err := a.orgKey(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	out := keySources{Sources: []string{}}
	for _, n := range nets {
		out.Sources = append(out.Sources, n.String())
	}
	if err := a.st.SetKeySources(ctx, k.ID, out.Sources); err != nil {
		return mapStoreError(opWrite, err)
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}
