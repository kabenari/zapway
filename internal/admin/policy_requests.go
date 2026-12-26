package admin

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zapway/zapway/internal/store"
)

// Policy requests (WI-65): a key's owner asks for another limit policy and an
// admin decides. Only an approval changes the key.

const maxReason = 500

type policyRequestDTO struct {
	ID          string     `json:"id"`
	KeyID       string     `json:"key_id"`
	KeyName     string     `json:"key_name"`
	PolicyID    string     `json:"policy_id"`
	PolicyName  string     `json:"policy_name"`
	RequestedBy string     `json:"requested_by"`
	Requester   string     `json:"requester"`
	Reason      string     `json:"reason"`
	Status      string     `json:"status"`
	DecidedBy   string     `json:"decided_by"`
	Note        string     `json:"note"`
	CreatedAt   time.Time  `json:"created_at"`
	DecidedAt   *time.Time `json:"decided_at"`
}

func checkText(field, s string, required bool) error {
	switch {
	case required && strings.TrimSpace(s) == "":
		return badRequest(field + " is required")
	case utf8.RuneCountInString(s) > maxReason || !utf8.ValidString(s):
		return badRequest(field + " may be at most 500 characters")
	}
	return nil
}

// requestResponses shows requests with the names of their keys, policies and
// requesters.
func (a *api) requestResponses(ctx context.Context, items []store.PolicyRequest) ([]policyRequestDTO, error) {
	orgID := principalFrom(ctx).User.OrgID
	names, err := a.labels(ctx, []string{dimKey, dimUser})
	if err != nil {
		return nil, err
	}
	policies, err := a.st.ListLimitPolicies(ctx, orgID)
	if err != nil {
		return nil, mapStoreError(opRead, err)
	}
	policyName := map[string]string{}
	for _, p := range policies {
		policyName[p.ID] = p.Name
	}
	out := []policyRequestDTO{}
	for _, r := range items {
		d := policyRequestDTO{ID: r.ID, KeyID: r.KeyID, KeyName: names[dimKey][r.KeyID], PolicyID: r.PolicyID,
			PolicyName: policyName[r.PolicyID], RequestedBy: r.RequestedBy, Requester: names[dimUser][r.RequestedBy],
			Reason: r.Reason, Status: r.Status, DecidedBy: r.DecidedBy, Note: r.Note, CreatedAt: r.CreatedAt.UTC()}
		if !r.DecidedAt.IsZero() {
			t := r.DecidedAt.UTC()
			d.DecidedAt = &t
		}
		out = append(out, d)
	}
	return out, nil
}

func (a *api) writePolicyRequests(w http.ResponseWriter, r *http.Request, keyID string) error {
	ctx := r.Context()
	items, err := a.st.ListPolicyRequests(ctx, principalFrom(ctx).User.OrgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	status := r.URL.Query().Get("status")
	items = slices.DeleteFunc(items, func(x store.PolicyRequest) bool {
		return (keyID != "" && x.KeyID != keyID) || (status != "" && x.Status != status)
	})
	out, err := a.requestResponses(ctx, items)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, struct {
		Data []policyRequestDTO `json:"data"`
	}{out})
	return nil
}

func (a *api) listPolicyRequests(w http.ResponseWriter, r *http.Request) error {
	return a.writePolicyRequests(w, r, "")
}

func (a *api) listKeyPolicyRequests(w http.ResponseWriter, r *http.Request) error {
	k, err := a.orgKey(r.Context(), a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	return a.writePolicyRequests(w, r, k.ID)
}

type policyRequestCreate struct {
	PolicyID string `json:"policy_id"`
	Reason   string `json:"reason"`
}

// createPolicyRequest records an owner's request. It changes nothing else.
func (a *api) createPolicyRequest(w http.ResponseWriter, r *http.Request) error {
	var req policyRequestCreate
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if err := checkText("reason", req.Reason, true); err != nil {
		return err
	}
	ctx := r.Context()
	u := principalFrom(ctx).User
	var made store.PolicyRequest
	err := a.st.InTx(ctx, func(tx store.Store) error {
		k, err := a.orgKey(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		teams, err := userTeamIDs(ctx, tx)
		if err != nil {
			return err
		}
		if !ownKey(k, u.ID, teams) {
			return forbidden("only the key's owner can ask for another policy")
		}
		p, err := assignablePolicy(ctx, tx, req.PolicyID)
		if err != nil {
			return err
		}
		if k.PolicyID != nil && *k.PolicyID == p.ID {
			return badRequest("the key already has this policy")
		}
		all, err := tx.ListPolicyRequests(ctx, u.OrgID)
		if err != nil {
			return mapStoreError(opRead, err)
		}
		if slices.ContainsFunc(all, func(x store.PolicyRequest) bool { return x.KeyID == k.ID && x.Status == store.RequestPending }) {
			return apiError{Status: http.StatusConflict, Code: codeConflict, Message: "this key already has a pending request"}
		}
		made, err = tx.CreatePolicyRequest(ctx, store.PolicyRequest{OrgID: u.OrgID, KeyID: k.ID, PolicyID: p.ID,
			RequestedBy: u.ID, Reason: req.Reason})
		if err != nil {
			return mapStoreError(opWrite, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	out, err := a.requestResponses(ctx, []store.PolicyRequest{made})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, out[0])
	return nil
}

type policyDecision struct {
	Note string `json:"note"`
}

func (a *api) approvePolicyRequest(w http.ResponseWriter, r *http.Request) error {
	return a.decidePolicyRequest(w, r, store.RequestApproved)
}

func (a *api) rejectPolicyRequest(w http.ResponseWriter, r *http.Request) error {
	return a.decidePolicyRequest(w, r, store.RequestRejected)
}

// decidePolicyRequest closes a pending request and, on approval, gives the key
// the policy in the same transaction. Nobody decides their own request.
func (a *api) decidePolicyRequest(w http.ResponseWriter, r *http.Request, status string) error {
	var req policyDecision
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if err := checkText("note", req.Note, false); err != nil {
		return err
	}
	ctx := r.Context()
	u := principalFrom(ctx).User
	var done store.PolicyRequest
	err := a.st.InTx(ctx, func(tx store.Store) error {
		k, err := a.orgKey(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		cur, err := tx.GetPolicyRequest(ctx, r.PathValue("request_id"))
		if err != nil {
			return mapStoreError(opRead, err)
		}
		if cur.OrgID != u.OrgID || cur.KeyID != k.ID {
			return notFound()
		}
		if cur.RequestedBy == u.ID {
			return forbidden("you cannot decide your own request")
		}
		if cur.Status != store.RequestPending {
			return apiError{Status: http.StatusConflict, Code: codeConflict, Message: "this request is already decided"}
		}
		cur.Status, cur.DecidedBy, cur.Note = status, u.ID, req.Note
		if err := tx.DecidePolicyRequest(ctx, cur); err != nil {
			return mapStoreError(opWrite, err)
		}
		if status == store.RequestApproved {
			p, err := assignablePolicy(ctx, tx, cur.PolicyID)
			if err != nil {
				return err
			}
			if _, err := setKeyPolicy(ctx, tx, k, p); err != nil {
				return err
			}
		}
		done, err = tx.GetPolicyRequest(ctx, cur.ID)
		if err != nil {
			return mapStoreError(opRead, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	out, err := a.requestResponses(ctx, []store.PolicyRequest{done})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out[0])
	return nil
}
