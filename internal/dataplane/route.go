package dataplane

import (
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/pkg/provider"
)

// checkLeaf returns the router's static capability check: a leaf whose provider
// failed to build is misconfigured, and one without the needed capability (or
// stream, on a stream request) is unsupported. need is provider.CapChat for chat
// and provider.CapEmbeddings for embeddings, which also requires the provider to
// implement provider.Embedder. It builds the provider on first use, which makes
// no network call.
func (h *chatHandler) checkLeaf(snap *snapshot.Snapshot, need provider.Capability, stream bool) func(*router.Leaf) router.Reason {
	return func(l *router.Leaf) router.Reason {
		tg := h.targets.get(snap, l.Provider)
		if tg.initErr != nil {
			return router.ReasonMisconfigured
		}
		if !slices.Contains(tg.manifest.Capabilities, need) ||
			(stream && !slices.Contains(tg.manifest.Capabilities, provider.CapStream)) {
			return router.ReasonUnsupported
		}
		if (need == provider.CapEmbeddings && tg.embedder == nil) ||
			(need == provider.CapSpeech && tg.speaker == nil) ||
			(need == provider.CapTranscription && tg.transcriber == nil) ||
			(need == provider.CapDecisions && tg.decider == nil) {
			return router.ReasonUnsupported
		}
		return router.ReasonNone
	}
}

// withoutProviders is check with every leaf of the given providers refused,
// for providers whose budget cannot take the request.
func withoutProviders(check func(*router.Leaf) router.Reason, spent []string) func(*router.Leaf) router.Reason {
	return func(l *router.Leaf) router.Reason {
		if slices.Contains(spent, l.Provider.ID) {
			return router.ReasonBudgetSpent
		}
		return check(l)
	}
}

// planPricing returns the resolved price and provider of every leaf that can
// serve, and the largest catalogue output limit among them. The limit is 0 (no
// cap) when any leaf has no known limit, because a cap from the other leaves
// could be wrong for it.
func (h *chatHandler) planPricing(plan *router.Plan) (rates []pricing.Rates, providers []string, maxOutput int) {
	known := true
	for _, l := range plan.Servable() {
		r, _ := h.pricing.Resolve(l.Provider.Type, l.Model.UpstreamID, l.Model.Pricing)
		rates, providers = append(rates, r), append(providers, l.Provider.ID)
		meta, ok := h.pricing.Meta(l.Provider.Type, l.Model.UpstreamID)
		if !ok || meta.MaxOutputTokens <= 0 {
			known = false
			continue
		}
		maxOutput = max(maxOutput, meta.MaxOutputTokens)
	}
	if !known {
		maxOutput = 0
	}
	return rates, providers, maxOutput
}

// routeError maps a Resolve or Run failure to the client error. Every message
// is a fixed string; the requested name only passes through clip. ok is false
// when err is neither a no-target nor an invalid-config error.
func routeError(err error, requested string) (apiError, bool) {
	var nt *router.NoTargetError
	switch {
	case errors.As(err, &nt):
		switch {
		case nt.Counts[router.ReasonIncompatibleSurface] > 0 &&
			(nt.Primary == router.ReasonIncompatibleSurface || nt.Primary == router.ReasonUnavailable):
			// D1: every target that could serve it natively is gone.
			return apiError{Status: http.StatusBadRequest, Type: typeInvalidRequest, Code: "incompatible_surface",
				Message: "No target can serve this request without translation, which would lose part of it."}, true
		case nt.Primary == router.ReasonDenied:
			return apiError{Status: http.StatusForbidden, Type: typePermission, Code: "model_denied",
				Message: fmt.Sprintf("The model '%s' is blocked by policy.", clip(requested, 100))}, true
		case nt.Primary == router.ReasonNotFound && nt.Via == router.ViaSlug:
			return apiError{Status: http.StatusNotFound, Type: typeInvalidRequest, Code: "model_not_found",
				Message: fmt.Sprintf("The model '%s' does not exist or you do not have access to it.", clip(requested, 100))}, true
		case nt.Primary == router.ReasonUnsupported:
			return apiError{Status: http.StatusBadRequest, Type: typeInvalidRequest, Code: "unsupported_capability",
				Message: "This provider does not support the requested capability."}, true
		case nt.Primary == router.ReasonMisconfigured:
			return apiError{Status: http.StatusBadGateway, Type: typeAPI, Code: "provider_misconfigured",
				Message: "The upstream provider is not configured correctly."}, true
		}
		return apiError{Status: http.StatusServiceUnavailable, Type: typeAPI, Code: "no_available_target",
			Message: "No target is available for this request."}, true
	case errors.Is(err, router.ErrInvalidConfig):
		return apiError{Status: http.StatusInternalServerError, Type: typeAPI, Code: "config_invalid",
			Message: "The routing config for this request is invalid."}, true
	}
	return apiError{}, false
}
