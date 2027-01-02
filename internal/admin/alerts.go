package admin

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/alerts"
	"github.com/zapway/zapway/internal/store"
)

// maxAlertChannels bounds the channels of one org.
const maxAlertChannels = 50

type alertResultDTO struct {
	Status string    `json:"status"`
	Error  string    `json:"error"`
	Time   time.Time `json:"time"`
}

// alertChannelDTO is one channel. It never holds a secret or the path of an
// address: SecretsSet names what is stored.
type alertChannelDTO struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Type       string   `json:"type"`
	Kinds      []string `json:"kinds"`
	TeamIDs    []string `json:"team_ids"`
	Enabled    bool     `json:"enabled"`
	Server     bool     `json:"server"` // set on the server, read-only
	Host       string   `json:"host,omitempty"`
	Region     string   `json:"region,omitempty"`
	Address    string   `json:"address,omitempty"`
	Username   string   `json:"username,omitempty"`
	From       string   `json:"from,omitempty"`
	To         []string `json:"to,omitempty"`
	SecretsSet []string `json:"secrets_set"`
	// LastResult is the newest delivery to the channel.
	LastResult *alertResultDTO `json:"last_result"`
	// SigningSecret is shown only in the answer that made it.
	SigningSecret string `json:"signing_secret,omitempty"`
}

type alertChannelListDTO struct {
	Data []alertChannelDTO `json:"data"`
}

type alertChannelCreate struct {
	Type string `json:"type"`
	alerts.Change
}

type alertTestDTO struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

type alertHistoryDTO struct {
	ID          string     `json:"id"`
	EventID     string     `json:"event_id"`
	Kind        string     `json:"kind"`
	Title       string     `json:"title"`
	Phase       string     `json:"phase"`
	ChannelID   string     `json:"channel_id"`
	ChannelName string     `json:"channel_name"`
	ChannelType string     `json:"channel_type"`
	Status      string     `json:"status"`
	Attempts    int        `json:"attempts"`
	NextAt      *time.Time `json:"next_at"` // while pending
	Error       string     `json:"error"`
	CreatedAt   time.Time  `json:"created_at"`
	SentAt      *time.Time `json:"sent_at"`
}

func (a *api) alertChannelDTO(ctx context.Context, c store.AlertChannel, server bool) (alertChannelDTO, error) {
	cfg := alerts.Config(c)
	out := alertChannelDTO{ID: c.ID, Name: c.Name, Type: c.Type, Kinds: c.Kinds, TeamIDs: c.TeamIDs, Enabled: c.Enabled,
		Server: server, Host: cfg.Host, Region: cfg.Region, Address: cfg.Address, Username: cfg.Username,
		From: cfg.From, To: cfg.To, SecretsSet: []string{}}
	if !server {
		out.SecretsSet = a.alerts.SecretsSet(c)
	}
	last, err := a.st.ListAlertHistory(ctx, store.AlertFilter{OrgID: principalFrom(ctx).User.OrgID, ChannelID: c.ID, Limit: 1})
	if err != nil {
		return out, mapStoreError(opRead, err)
	}
	if len(last) == 1 {
		d := last[0]
		at := d.CreatedAt
		if !d.SentAt.IsZero() {
			at = d.SentAt
		}
		out.LastResult = &alertResultDTO{Status: d.Status, Error: d.Error, Time: at.UTC()}
	}
	return out, nil
}

// listAlertChannels lists the org's channels, then those set on the server.
func (a *api) listAlertChannels(w http.ResponseWriter, r *http.Request) error {
	all, err := a.st.ListAlertChannels(r.Context())
	if err != nil {
		return mapStoreError(opRead, err)
	}
	org := principalFrom(r.Context()).User.OrgID
	out := alertChannelListDTO{Data: []alertChannelDTO{}}
	add := func(c store.AlertChannel, server bool) error {
		d, err := a.alertChannelDTO(r.Context(), c, server)
		out.Data = append(out.Data, d)
		return err
	}
	for _, c := range all {
		if c.OrgID == org {
			if err := add(c, false); err != nil {
				return err
			}
		}
	}
	for _, c := range a.alerts.ServerChannels() {
		if err := add(c, true); err != nil {
			return err
		}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// alertChannel is the caller's org's saved channel named in the path.
func (a *api) alertChannel(r *http.Request) (store.AlertChannel, error) {
	c, err := a.st.GetAlertChannel(r.Context(), r.PathValue("id"))
	if err != nil {
		return c, mapStoreError(opRead, err)
	}
	if c.OrgID != principalFrom(r.Context()).User.OrgID {
		return c, notFound()
	}
	return c, nil
}

// applyAlertChange checks a change and returns the channel to save.
func (a *api) applyAlertChange(ctx context.Context, c store.AlertChannel, ch alerts.Change, rotate bool) (store.AlertChannel, string, error) {
	if ch.TeamIDs != nil {
		for _, id := range *ch.TeamIDs {
			t, err := a.st.GetTeam(ctx, id)
			if errors.Is(err, store.ErrNotFound) || (err == nil && t.OrgID != c.OrgID) {
				return c, "", invalidReference("team_ids names a team that does not exist")
			}
			if err != nil {
				return c, "", mapStoreError(opRead, err)
			}
		}
	}
	out, secret, err := a.alerts.Apply(c, ch, rotate)
	var bad *alerts.InputError
	switch {
	case errors.Is(err, alerts.ErrNoMasterKey):
		return c, "", apiError{Status: http.StatusConflict, Code: codeMasterKeyMissing, Message: "set GW_MASTER_KEY to store alert channels"}
	case errors.As(err, &bad):
		return c, "", badRequest(bad.Msg)
	case err != nil:
		return c, "", mapStoreError(opWrite, err)
	}
	return out, secret, nil
}

func (a *api) writeAlertChannel(w http.ResponseWriter, r *http.Request, status int, c store.AlertChannel, secret string) error {
	d, err := a.alertChannelDTO(r.Context(), c, false)
	if err != nil {
		return err
	}
	d.SigningSecret = secret
	writeJSON(w, status, d)
	return nil
}

// createAlertChannel adds a channel.
func (a *api) createAlertChannel(w http.ResponseWriter, r *http.Request) error {
	var req alertChannelCreate
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	org := principalFrom(r.Context()).User.OrgID
	all, err := a.st.ListAlertChannels(r.Context())
	if err != nil {
		return mapStoreError(opRead, err)
	}
	if len(slices.DeleteFunc(all, func(c store.AlertChannel) bool { return c.OrgID != org })) >= maxAlertChannels {
		return badRequest("there are too many alert channels; delete one first")
	}
	enabled := req.Enabled == nil || *req.Enabled
	c, secret, err := a.applyAlertChange(r.Context(), store.AlertChannel{ID: store.NewID(store.PrefixAlertChannel),
		OrgID: org, Type: req.Type, Enabled: enabled}, req.Change, false)
	if err != nil {
		return err
	}
	if c, err = a.st.CreateAlertChannel(r.Context(), c); err != nil {
		return mapStoreError(opWrite, err)
	}
	return a.writeAlertChannel(w, r, http.StatusCreated, c, secret)
}

// getAlertChannel reads one channel.
func (a *api) getAlertChannel(w http.ResponseWriter, r *http.Request) error {
	c, err := a.alertChannel(r)
	if err != nil {
		return err
	}
	return a.writeAlertChannel(w, r, http.StatusOK, c, "")
}

func (a *api) saveAlertChange(w http.ResponseWriter, r *http.Request, ch alerts.Change, rotate bool) error {
	c, err := a.alertChannel(r)
	if err != nil {
		return err
	}
	c, secret, err := a.applyAlertChange(r.Context(), c, ch, rotate)
	if err != nil {
		return err
	}
	if c, err = a.st.UpdateAlertChannel(r.Context(), c); err != nil {
		return mapStoreError(opWrite, err)
	}
	return a.writeAlertChannel(w, r, http.StatusOK, c, secret)
}

// updateAlertChannel changes a channel. A secret left out is kept.
func (a *api) updateAlertChannel(w http.ResponseWriter, r *http.Request) error {
	var req alerts.Change
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	return a.saveAlertChange(w, r, req, false)
}

// rotateAlertSigningSecret makes a webhook channel a new signing secret.
func (a *api) rotateAlertSigningSecret(w http.ResponseWriter, r *http.Request) error {
	return a.saveAlertChange(w, r, alerts.Change{}, true)
}

// deleteAlertChannel removes a channel; its history stays.
func (a *api) deleteAlertChannel(w http.ResponseWriter, r *http.Request) error {
	c, err := a.alertChannel(r)
	if err != nil {
		return err
	}
	if err := a.st.DeleteAlertChannel(r.Context(), c.ID); err != nil {
		return mapStoreError(opDelete, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// testAlertChannel sends one message now and says what came back.
func (a *api) testAlertChannel(w http.ResponseWriter, r *http.Request) error {
	c, err := a.alertChannel(r)
	if err != nil {
		return err
	}
	out := alertTestDTO{OK: true}
	if err := a.alerts.Test(r.Context(), c); err != nil {
		out = alertTestDTO{Error: err.Error()} // a fixed phrase
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// listAlertHistory lists the org's deliveries, newest first.
func (a *api) listAlertHistory(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	limit, _, err := pageParams(q)
	if err != nil {
		return err
	}
	f := store.AlertFilter{OrgID: principalFrom(r.Context()).User.OrgID, Status: q.Get("status"),
		ChannelID: q.Get("channel_id"), Kind: q.Get("kind"), Limit: limit + 1}
	if f.Status != "" && !slices.Contains([]string{store.DeliveryPending, store.DeliverySent, store.DeliveryFailed}, f.Status) {
		return badRequest("status must be pending, sent or failed")
	}
	if f.Kind != "" && !slices.Contains(alerts.Kinds, f.Kind) {
		return badRequest("unknown alert kind")
	}
	if cursor := q.Get("cursor"); cursor != "" {
		ms, id, ok := strings.Cut(cursor, ".")
		n, err := strconv.ParseInt(ms, 10, 64)
		if !ok || err != nil || id == "" {
			return badRequest("cursor is not a cursor of this list")
		}
		f.BeforeTime, f.BeforeID = time.UnixMilli(n), id
	}
	rows, err := a.st.ListAlertHistory(r.Context(), f)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	out := listResponse[alertHistoryDTO]{Data: []alertHistoryDTO{}}
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		next := strconv.FormatInt(last.CreatedAt.UnixMilli(), 10) + "." + last.ID
		out.NextAfter = &next
	}
	for _, d := range rows {
		item := alertHistoryDTO{ID: d.ID, EventID: d.EventID, Kind: d.Kind, Title: strings.TrimPrefix(d.Title, "zapway: "),
			Phase: d.Phase, ChannelID: d.ChannelID, ChannelName: d.ChannelName, ChannelType: d.ChannelType,
			Status: d.Status, Attempts: d.Attempts, Error: d.Error, CreatedAt: d.CreatedAt.UTC(), SentAt: timeOrNil(d.SentAt)}
		if d.Status == store.DeliveryPending {
			item.NextAt = timeOrNil(d.NextAt)
		}
		out.Data = append(out.Data, item)
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}
