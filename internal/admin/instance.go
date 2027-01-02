package admin

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/zapway/zapway/internal/requestlog"
	"github.com/zapway/zapway/internal/settings"
)

// LogRetention previews what a shorter request log retention would delete.
// *requestlog.Sink implements it.
type LogRetention interface {
	Preview(ctx context.Context, d time.Duration) (requestlog.Removal, error)
}

// ServerSetting is a setting only the server can change. Its value is never
// shown.
type ServerSetting struct {
	Name string `json:"name"`
	Env  string `json:"env"`
	Set  bool   `json:"set"`
}

type switchDTO struct {
	Value  bool   `json:"value"`
	Source string `json:"source"` // server, saved or default
}

type retentionDTO struct {
	Days   int    `json:"days"`
	Source string `json:"source"`
	// Available is false when this deployment has no request log.
	Available bool `json:"available"`
}

type settingsDTO struct {
	SecurityChecks switchDTO       `json:"security_checks"`
	ModelWatch     switchDTO       `json:"model_watch"`
	LogRetention   retentionDTO    `json:"log_retention"`
	ServerOnly     []ServerSetting `json:"server_only"`
}

type settingsUpdate struct {
	SecurityChecks   *bool `json:"security_checks"`
	ModelWatch       *bool `json:"model_watch"`
	LogRetentionDays *int  `json:"log_retention_days"`
	// ConfirmDelete agrees to the logs a shorter retention deletes.
	ConfirmDelete bool `json:"confirm_delete"`
}

type retentionPreviewDTO struct {
	Days       int        `json:"days"`
	Rows       int64      `json:"rows"`
	OldestKept *time.Time `json:"oldest_kept"`
}

const codeConfirmRequired = "confirm_required"

func (a *api) settingsView(ctx context.Context) (settingsDTO, error) {
	out := settingsDTO{ServerOnly: append([]ServerSetting{}, a.serverOnly...)}
	var err error
	sw := func(key string) switchDTO {
		v, source, e := a.settings.Get(ctx, key)
		err = errors.Join(err, e)
		return switchDTO{Value: v == settings.Switch(true), Source: source}
	}
	out.SecurityChecks, out.ModelWatch = sw(settings.SecurityChecks), sw(settings.ModelWatch)
	days, source, e := a.settings.Get(ctx, settings.LogRetention)
	if err = errors.Join(err, e); err != nil {
		return out, mapStoreError(opRead, err)
	}
	n, e := strconv.Atoi(days)
	if e != nil {
		return out, mapStoreError(opRead, e)
	}
	out.LogRetention = retentionDTO{Days: n, Source: source, Available: a.retention != nil}
	return out, nil
}

// getSettings reads the instance settings and where each comes from.
func (a *api) getSettings(w http.ResponseWriter, r *http.Request) error {
	out, err := a.settingsView(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (a *api) previewRetention(ctx context.Context, days int) (retentionPreviewDTO, error) {
	var out retentionPreviewDTO
	if a.retention == nil {
		return out, nil
	}
	got, err := a.retention.Preview(ctx, time.Duration(days)*24*time.Hour)
	if err != nil {
		return out, apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
	}
	return retentionPreviewDTO{Days: got.Days, Rows: got.Rows, OldestKept: timeOrNil(got.OldestKept)}, nil
}

// previewLogRetention says what keeping the log for ?days=N would delete.
func (a *api) previewLogRetention(w http.ResponseWriter, r *http.Request) error {
	days, err := strconv.Atoi(r.URL.Query().Get("days"))
	if err != nil || days < 1 || days > settings.MaxRetentionDays {
		return badRequest("days must be a whole number from 1 to 365")
	}
	out, err := a.previewRetention(r.Context(), days)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// putSettings saves the settings sent. Nothing is saved when any of them is
// refused.
func (a *api) putSettings(w http.ResponseWriter, r *http.Request) error {
	var req settingsUpdate
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	now, err := a.settingsView(r.Context())
	if err != nil {
		return err
	}
	type change struct{ key, value, source string }
	var changes []change
	if v := req.SecurityChecks; v != nil {
		changes = append(changes, change{settings.SecurityChecks, settings.Switch(*v), now.SecurityChecks.Source})
	}
	if v := req.ModelWatch; v != nil {
		changes = append(changes, change{settings.ModelWatch, settings.Switch(*v), now.ModelWatch.Source})
	}
	if v := req.LogRetentionDays; v != nil {
		if *v < 1 || *v > settings.MaxRetentionDays {
			return badRequest("log_retention_days must be from 1 to 365")
		}
		changes = append(changes, change{settings.LogRetention, strconv.Itoa(*v), now.LogRetention.Source})
	}
	for _, c := range changes {
		if c.source == settings.FromServer {
			return apiError{Status: http.StatusConflict, Code: codeConflict, Message: "this setting is set on the server"}
		}
	}
	if v := req.LogRetentionDays; v != nil && *v < now.LogRetention.Days && !req.ConfirmDelete {
		lost, err := a.previewRetention(r.Context(), *v)
		if err != nil {
			return err
		}
		if lost.Days > 0 || lost.Rows > 0 {
			return apiError{Status: http.StatusConflict, Code: codeConfirmRequired,
				Message: "a shorter retention deletes request logs; send confirm_delete to go on"}
		}
	}
	for _, c := range changes {
		if err := a.settings.Save(r.Context(), c.key, c.value); err != nil {
			return mapStoreError(opWrite, err)
		}
	}
	return a.getSettings(w, r)
}
