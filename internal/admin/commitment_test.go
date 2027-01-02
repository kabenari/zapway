package admin_test

import "testing"

func TestProviderCommitmentAPI(t *testing.T) {
	f := newFx(t)
	url := apiBase + "/providers/" + f.mkProvider("committed") + "/commitment"
	body := func(change ...any) map[string]any {
		m := map[string]any{"kind": "credit", "amount_usd": 100, "used_before_usd": 95,
			"starts_at": "2020-01-01T00:00:00Z", "ends_at": "2099-01-01T00:00:00Z"}
		for i := 0; i+1 < len(change); i += 2 {
			m[change[i].(string)] = change[i+1]
		}
		return m
	}
	type reply struct {
		Commitment *struct {
			Kind     string   `json:"kind"`
			UsedUSD  float64  `json:"used_usd"`
			Warnings []string `json:"warnings"`
		} `json:"commitment"`
		Note string `json:"note"`
	}
	read := func() (out reply) {
		t.Helper()
		r := f.do("GET", url, nil)
		f.must(r, 200)
		r.JSON(t, &out)
		return out
	}
	if got := read(); got.Commitment != nil || got.Note != "Only calls through this gateway are counted." {
		t.Errorf("empty = %+v", got)
	}
	f.must(f.do("DELETE", url, nil), 404)
	for _, bad := range []map[string]any{
		body("kind", "gift"), body("amount_usd", 0), body("amount_usd", 2e9), body("used_before_usd", -1),
		body("ends_at", "2019-01-01T00:00:00Z"), body("starts_at", "soon"),
	} {
		f.must(f.do("PUT", url, bad), 400)
	}
	f.must(f.do("PUT", apiBase+"/providers/prov_nope/commitment", body()), 404)
	f.must(f.do("PUT", url, body()), 200)
	got := read()
	if c := got.Commitment; c == nil || c.Kind != "credit" || c.UsedUSD != 95 || len(c.Warnings) != 1 || c.Warnings[0] != "nearly_used" {
		t.Errorf("commitment = %+v", got.Commitment)
	}
	f.must(f.do("DELETE", url, nil), 204)
	if got := read(); got.Commitment != nil {
		t.Errorf("after delete = %+v", got.Commitment)
	}
}
