package openaicompat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

var _ provider.Embedder = (*Adapter)(nil)

// maxEmbeddingBody caps an embeddings success body. It is larger than
// maxSuccessBody because a full batch (2,048 inputs of 3,072 floats) is well
// over 100 MiB of JSON.
const maxEmbeddingBody = 256 << 20

// embeddingsPath is the path (and optional query) of one embeddings call.
func (a *Adapter) embeddingsPath(model string) string {
	if a.opts.EmbeddingsPath != nil {
		return a.opts.EmbeddingsPath(model)
	}
	return "/embeddings"
}

// Embed sends one embeddings request. Vectors are kept as the upstream's raw
// JSON: the adapter never decodes or re-encodes a number.
func (a *Adapter) Embed(ctx context.Context, req *canonical.EmbeddingRequest) (*canonical.EmbeddingResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, gwerr.Wrap(gwerr.KindBadRequest, err)
	}
	resp, credID, err := a.send(ctx, http.MethodPost, a.embeddingsPath(req.Model), body, "application/json")
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxEmbeddingBody+1))
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			a.report(credID, cerr)
			return nil, cerr
		}
		terr := gwerr.FromTransport(err)
		a.report(credID, terr)
		return nil, terr
	}
	if len(raw) > maxEmbeddingBody {
		terr := gwerr.Wrap(gwerr.KindUpstream, errors.New("response body exceeds the size limit"))
		a.report(credID, terr)
		return nil, terr
	}
	out, err := decodeEmbeddingResponse(raw)
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	a.report(credID, nil)
	return out, nil
}

// decodeEmbeddingResponse decodes {object, data[], model, usage}. Every vector
// must be present.
func decodeEmbeddingResponse(body []byte) (*canonical.EmbeddingResponse, error) {
	var env struct {
		Object string                    `json:"object"`
		Data   []canonical.EmbeddingData `json:"data"`
		Model  string                    `json:"model"`
		Usage  *wireUsage                `json:"usage"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, gwerr.Wrap(gwerr.KindUpstream, fmt.Errorf("decode embeddings response: %w", err))
	}
	if len(env.Data) == 0 {
		return nil, gwerr.Wrap(gwerr.KindUpstream, errors.New("decode embeddings response: no data"))
	}
	for i := range env.Data {
		e := bytes.TrimSpace(env.Data[i].Embedding)
		if len(e) == 0 || bytes.Equal(e, []byte("null")) {
			return nil, gwerr.Wrap(gwerr.KindUpstream, errors.New("decode embeddings response: empty embedding"))
		}
		if env.Data[i].Object == "" {
			env.Data[i].Object = "embedding"
		}
	}
	out := &canonical.EmbeddingResponse{Object: "list", Data: env.Data, Model: env.Model}
	if u := env.Usage.canonical(); u != nil {
		out.Usage = &canonical.Usage{PromptTokens: u.PromptTokens, TotalTokens: u.TotalTokens}
	}
	return out, nil
}
