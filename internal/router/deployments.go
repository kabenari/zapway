package router

import (
	"encoding/json"
	"fmt"
)

// MaxDeployments is the most deployments one public model name may have.
const MaxDeployments = 32

// Deployment is one "provider/model" slug behind a public model name.
type Deployment struct {
	Model  string  `json:"model"`
	Weight float64 `json:"weight"`
}

// Deployments returns the deployments of a config body that is a model
// deployment group: a root roundrobin over models, without conditions. ok is
// false for every other body, including an invalid one.
func Deployments(raw json.RawMessage) (out []Deployment, ok bool) {
	c, err := Parse(raw)
	if err != nil || c.root == nil || c.root.mode != strategyRR || len(c.conds) > 0 {
		return nil, false
	}
	for _, k := range c.root.kids {
		out = append(out, Deployment{Model: k.slug, Weight: k.weight})
	}
	return out, true
}

// DeploymentBody returns the config body routing to targets. Root fields of
// prev other than strategy and targets (retry, timeouts) are kept; prev may be
// nil.
func DeploymentBody(prev json.RawMessage, targets []Deployment) (json.RawMessage, error) {
	body := map[string]json.RawMessage{}
	if len(prev) > 0 {
		if err := json.Unmarshal(prev, &body); err != nil {
			return nil, fmt.Errorf("router: previous config body: %w", err)
		}
	}
	t, err := json.Marshal(targets)
	if err != nil {
		return nil, fmt.Errorf("router: deployments: %w", err)
	}
	body["strategy"] = json.RawMessage(`{"mode":"` + strategyRR + `"}`)
	body["targets"] = t
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("router: config body: %w", err)
	}
	return raw, Validate(raw)
}
