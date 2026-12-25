package router

import (
	"encoding/json"
	"testing"
)

func TestCondMatch(t *testing.T) {
	mk := func(ifBody string) cond {
		var m map[string]json.RawMessage
		must(t, json.Unmarshal([]byte(ifBody), &m))
		ms, err := compileIf(m, "if")
		must(t, err)
		return cond{ms: ms}
	}
	tests := []struct {
		name string
		ifb  string
		v    reqView
		want bool
	}{
		{"exact tag", `{"metadata.env":"dev"}`, reqView{tags: map[string]string{"env": "dev"}}, true},
		{"tag differs", `{"metadata.env":"dev"}`, reqView{tags: map[string]string{"env": "prod"}}, false},
		{"tag is case sensitive", `{"metadata.env":"dev"}`, reqView{tags: map[string]string{"env": "Dev"}}, false},
		{"absent tag never matches", `{"metadata.env":"dev"}`, reqView{}, false},
		{"any-of hit", `{"metadata.env":["dev","qa"]}`, reqView{tags: map[string]string{"env": "qa"}}, true},
		{"any-of miss", `{"metadata.env":["dev","qa"]}`, reqView{tags: map[string]string{"env": "prod"}}, false},
		{"model glob crosses slash", `{"model":"openai/*"}`, reqView{model: "openai/gpt-5"}, true},
		{"model exact miss", `{"model":"team-a"}`, reqView{model: "team-b"}, false},
		{"model any-of", `{"model":["x","team-*"]}`, reqView{model: "team-b"}, true},
		{"stream true", `{"stream":true}`, reqView{stream: true}, true},
		{"stream false vs true", `{"stream":false}`, reqView{stream: true}, false},
		{"all entries must hold", `{"metadata.env":"dev","stream":true}`, reqView{tags: map[string]string{"env": "dev"}}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := mk(tc.ifb)
			if got := c.match(tc.v); got != tc.want {
				t.Errorf("match = %v, want %v", got, tc.want)
			}
		})
	}
}
