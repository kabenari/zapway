package bedrock

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

// ListModels calls ListFoundationModels, which lists the region's foundation
// models with their lifecycle and is not paginated:
// https://docs.aws.amazon.com/bedrock/latest/APIReference/API_ListFoundationModels.html
// https://docs.aws.amazon.com/bedrock/latest/APIReference/API_FoundationModelLifecycle.html
// The caller needs bedrock:ListFoundationModels. Inference profiles, custom and
// imported models are not in the list.
//
// The control plane has its own host, known for the default runtime host only.
// A custom base_url gives provider.ErrNotSupported, unless it is loopback.
func (a *Adapter) ListModels(ctx context.Context) ([]provider.ModelInfo, error) {
	u := *a.base
	switch {
	case u.String() == runtimeHost(a.settings.Region):
		u.Host = "bedrock." + strings.TrimPrefix(u.Host, "bedrock-runtime.")
	case !isLoopback(u.Hostname()):
		return nil, provider.ErrNotSupported
	}
	u.Path, u.RawPath = strings.TrimRight(u.Path, "/")+"/foundation-models", ""

	cred, err := a.pick(ctx)
	if err != nil {
		return nil, err
	}
	awsCreds, _, err := a.res.retrieve(ctx, cred)
	if err != nil {
		a.report(cred.ID, err)
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, gwerr.Wrap(gwerr.KindUpstream, errors.New("build request failed"))
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "zapway")
	if err := a.sign(ctx, req, awsCreds, nil); err != nil {
		return nil, err
	}
	resp, err := a.client.Do(req)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		return nil, gwerr.FromTransport(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		mapped := a.MapError(resp, raw)
		// Not reported to the pool: a missing list permission must not cool a
		// key that serves calls well.
		return nil, mapped
	}
	body, err := readSuccessBody(ctx, resp.Body)
	if err != nil {
		return nil, err
	}
	var list struct {
		ModelSummaries []struct {
			ModelID        string `json:"modelId"`
			ModelName      string `json:"modelName"`
			ModelLifecycle struct {
				Status        string          `json:"status"`
				EndOfLifeTime json.RawMessage `json:"endOfLifeTime"`
			} `json:"modelLifecycle"`
		} `json:"modelSummaries"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, gwerr.Wrap(gwerr.KindUpstream, errors.New("undecodable models list"))
	}
	out := make([]provider.ModelInfo, 0, len(list.ModelSummaries))
	for _, m := range list.ModelSummaries {
		name := m.ModelName
		if name == "" {
			name = m.ModelID
		}
		out = append(out, provider.ModelInfo{ID: m.ModelID, DisplayName: name,
			Deprecated: m.ModelLifecycle.Status == "LEGACY", ShutdownAt: timestamp(m.ModelLifecycle.EndOfLifeTime)})
	}
	slices.SortFunc(out, func(a, b provider.ModelInfo) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// timestamp reads an AWS timestamp, which the API reference types without
// saying the wire form: ISO 8601 text or epoch seconds. Zero if neither.
func timestamp(raw json.RawMessage) time.Time {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return time.Time{}
		}
		return t.UTC()
	}
	var secs float64
	if json.Unmarshal(raw, &secs) != nil || secs <= 0 {
		return time.Time{}
	}
	return time.Unix(int64(secs), 0).UTC()
}
