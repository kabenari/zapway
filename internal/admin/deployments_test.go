package admin_test

import (
	"encoding/json"
	"testing"
)

func TestModelDeployments(t *testing.T) {
	f := newFx(t)
	pid := f.must(f.do("POST", apiBase+"/providers", map[string]any{
		"slug": "lab", "type": "openai-compatible", "name": "Lab", "base_url": "http://localhost:11434/v1",
	}), 201)
	for _, m := range []string{"one", "two"} {
		f.must(f.do("POST", apiBase+"/models", map[string]any{"provider_id": pid, "name": m}), 201)
	}
	path := apiBase + "/model-deployments"
	two := []map[string]any{{"model": "lab/one", "weight": 2}, {"model": "lab/two"}}

	for name, body := range map[string]map[string]any{
		"unknown model": {"name": "m", "deployments": []map[string]any{{"model": "lab/none"}}},
		"empty":         {"name": "m", "deployments": []map[string]any{}},
		"twice":         {"name": "m", "deployments": []map[string]any{{"model": "lab/one"}, {"model": "lab/one"}}},
		"all off":       {"name": "m", "deployments": []map[string]any{{"model": "lab/one", "weight": 0}}},
		"bad name":      {"name": "a/b", "deployments": two},
	} {
		if r := f.do("POST", path, body); r.Code != 400 {
			t.Errorf("%s = %d", name, r.Code)
		}
	}

	id := f.must(f.do("POST", path, map[string]any{"name": "gpt-5.6", "deployments": two}), 201)
	if r := f.do("POST", path, map[string]any{"name": "gpt-5.6", "deployments": two}); r.Code != 409 {
		t.Errorf("duplicate name = %d", r.Code)
	}
	list := func() (names []string, weights []float64) {
		t.Helper()
		r := f.do("GET", path, nil)
		var out struct {
			Data []struct {
				Name        string `json:"name"`
				Deployments []struct {
					Weight float64 `json:"weight"`
				} `json:"deployments"`
			} `json:"data"`
		}
		if err := json.Unmarshal(r.Body, &out); err != nil || r.Code != 200 {
			t.Fatalf("list = %d %v", r.Code, err)
		}
		for _, d := range out.Data {
			names = append(names, d.Name)
			for _, x := range d.Deployments {
				weights = append(weights, x.Weight)
			}
		}
		return names, weights
	}
	if names, w := list(); len(names) != 1 || len(w) != 2 || w[0] != 2 || w[1] != 1 {
		t.Errorf("list = %v %v", names, w)
	}

	if r := f.do("PATCH", path+"/"+id, map[string]any{"name": "gpt-next", "deployments": two[:1]}); r.Code != 200 {
		t.Fatalf("patch = %d %s", r.Code, r.Body)
	}
	if names, w := list(); len(names) != 1 || names[0] != "gpt-next" || len(w) != 1 {
		t.Errorf("list after patch = %v %v", names, w)
	}

	// An alias to a hand-written config is not a model deployment.
	cfg := f.must(f.do("POST", apiBase+"/configs", map[string]any{"name": "c", "body": map[string]any{"model": "lab/one"}}), 201)
	al := f.must(f.do("POST", apiBase+"/aliases", map[string]any{"name": "plain", "config_id": cfg}), 201)
	if r := f.do("DELETE", path+"/"+al, nil); r.Code != 404 {
		t.Errorf("delete plain alias = %d", r.Code)
	}
	if names, _ := list(); len(names) != 1 {
		t.Errorf("plain alias listed: %v", names)
	}

	if r := f.do("DELETE", path+"/"+id, nil); r.Code != 204 {
		t.Fatalf("delete = %d %s", r.Code, r.Body)
	}
	// Its config went with it, so the name is free again.
	f.must(f.do("POST", path, map[string]any{"name": "gpt-next", "deployments": two}), 201)
}
