package admin_test

import (
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/zapway/zapway/internal/admin"
)

var httpMethods = []string{"get", "post", "put", "patch", "delete"}

type specOp struct {
	ID        string
	Public    bool
	Roles     []string
	Responses map[string]any
}

func loadSpec(t *testing.T) (doc map[string]any, ops map[string]specOp) {
	t.Helper()
	f := newFx(t)
	r := f.send(req{method: "GET", path: apiBase + "/openapi.yaml"})
	if r.Code != 200 {
		t.Fatalf("openapi.yaml = %d", r.Code)
	}
	if err := yaml.Unmarshal(r.Body, &doc); err != nil {
		t.Fatalf("spec is not valid YAML: %v", err)
	}
	ops = map[string]specOp{}
	paths, _ := doc["paths"].(map[string]any)
	for p, item := range paths {
		im, _ := item.(map[string]any)
		for _, m := range httpMethods {
			op, ok := im[m].(map[string]any)
			if !ok {
				continue
			}
			so := specOp{}
			so.ID, _ = op["operationId"].(string)
			if sec, has := op["security"]; has {
				l, _ := sec.([]any)
				so.Public = len(l) == 0
			}
			roles, _ := op["x-roles"].([]any)
			for _, r := range roles {
				name, _ := r.(string)
				so.Roles = append(so.Roles, name)
			}
			so.Responses, _ = op["responses"].(map[string]any)
			ops[strings.ToUpper(m)+" "+p] = so
		}
	}
	return doc, ops
}

func TestOpenAPIMatchesRoutes(t *testing.T) {
	_, ops := loadSpec(t)
	seen := map[string]bool{}
	for _, rt := range admin.Routes() {
		key := rt.Method + " " + rt.Path
		seen[key] = true
		op, ok := ops[key]
		switch {
		case !ok:
			t.Errorf("route %s is missing from the spec", key)
		case op.ID != rt.OperationID:
			t.Errorf("%s: operationId = %q, route has %q", key, op.ID, rt.OperationID)
		case op.Public != rt.Public:
			t.Errorf("%s: spec public = %v, route public = %v", key, op.Public, rt.Public)
		case !slices.Equal(op.Roles, rt.Roles):
			t.Errorf("%s: spec x-roles = %v, route allows %v", key, op.Roles, rt.Roles)
		}
	}
	for key := range ops {
		if !seen[key] {
			t.Errorf("spec operation %s has no route", key)
		}
	}
}

func TestOpenAPIRefsResolve(t *testing.T) {
	doc, _ := loadSpec(t)
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if ref, ok := x["$ref"].(string); ok {
				cur := any(doc)
				for part := range strings.SplitSeq(strings.TrimPrefix(ref, "#/"), "/") {
					m, ok := cur.(map[string]any)
					if !ok || m[part] == nil {
						t.Errorf("$ref %s does not resolve (at %q)", ref, part)
						break
					}
					cur = m[part]
				}
			}
			for _, c := range x {
				walk(c)
			}
		case []any:
			for _, c := range x {
				walk(c)
			}
		}
	}
	walk(doc)
}

func TestOpenAPIErrorsDeclared(t *testing.T) {
	_, ops := loadSpec(t)
	for key, op := range ops {
		if op.Public {
			if _, ok := op.Responses["default"]; !ok && key != "GET /openapi.yaml" {
				t.Errorf("%s does not declare a default error response", key)
			}
			continue
		}
		for _, code := range []string{"401", "403", "default"} {
			if _, ok := op.Responses[code]; !ok {
				t.Errorf("%s does not declare %s", key, code)
			}
		}
	}
}

func TestOpenAPIServedUnauthenticated(t *testing.T) {
	f := newFx(t)
	r := f.send(req{method: "GET", path: apiBase + "/openapi.yaml"})
	if r.Code != 200 || r.Header.Get("Content-Type") != "application/yaml" {
		t.Fatalf("= %d %s", r.Code, r.Header.Get("Content-Type"))
	}
	var doc struct{ OpenAPI string }
	if err := yaml.Unmarshal(r.Body, &doc); err != nil || doc.OpenAPI != "3.1.0" {
		t.Errorf("openapi = %q, %v", doc.OpenAPI, err)
	}
}
