package openaicompat

import (
	"context"
	"net/http"
)

// Do sends one POST for a provider built on this adapter, with its
// authentication, settings and error mapping, and returns the open 2xx
// response. The outcome is reported to the credential pool.
func (a *Adapter) Do(ctx context.Context, path, contentType string, body []byte) (*http.Response, error) {
	resp, credID, err := a.sendTyped(ctx, http.MethodPost, path, contentType, body, "*/*")
	a.report(credID, err)
	return resp, err
}
