package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// selfTest asks the gateway you sign in to to check itself. It takes no
// target: the gateway only ever tests itself.
func selfTest(ctx context.Context, args []string, env lookup, stdout io.Writer) error {
	server := defaultServer
	if v, ok := env("GWCTL_SERVER"); ok && v != "" {
		server = v
	}
	fs := flag.NewFlagSet("selftest", flag.ContinueOnError)
	fs.StringVar(&server, "server", server, "admin plane URL (GWCTL_SERVER)")
	insecure := fs.Bool("insecure-http", false, "allow plain http to a host that is not loopback")
	key := fs.String("key", "", "id of the key that pays for the prompt attacks")
	model := fs.String("model", "", "provider/model the prompt attacks are sent to")
	yes := fs.Bool("yes", false, "run the prompt attacks after showing their estimated cost")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 || (*key == "") != (*model == "") {
		return errors.New(usage)
	}
	base, err := checkServer(server, *insecure)
	if err != nil {
		return err
	}
	c, logout, err := connect(ctx, base, env)
	if err != nil {
		return err
	}
	defer logout()

	var out strings.Builder
	defer func() { _, _ = io.WriteString(stdout, out.String()) }()
	var report struct {
		Passed, Failed int
		Checks         []struct{ Title, Status, Detail, Fix string }
		NotChecked     []string `json:"not_checked"`
	}
	if err := c.post(ctx, "/api/v1/security/self-test", nil, &report); err != nil {
		return err
	}
	for _, ch := range report.Checks {
		fmt.Fprintf(&out, "%s  %s: %s\n", strings.ToUpper(ch.Status), ch.Title, ch.Detail)
		if ch.Fix != "" {
			fmt.Fprintf(&out, "      fix: %s\n", ch.Fix)
		}
	}
	fmt.Fprintf(&out, "%d passed, %d failed\n", report.Passed, report.Failed)
	notChecked := report.NotChecked

	through := 0
	if *key != "" {
		var est struct {
			KeyName    string   `json:"key_name"`
			Prompts    int      `json:"prompts"`
			Cost       float64  `json:"estimated_cost_usd"`
			Guardrails []string `json:"guardrails"`
		}
		q := url.Values{"key_id": {*key}, "model": {*model}}
		if err := c.do(ctx, http.MethodGet, "/api/v1/security/self-test/prompts?"+q.Encode(), nil, &est); err != nil {
			return err
		}
		fmt.Fprintf(&out, "\nprompt attacks: %d prompts to %s, paid by key %q, about $%.6f; named guardrails: %s\n",
			est.Prompts, *model, est.KeyName, est.Cost, strings.Join(est.Guardrails, ", "))
		if !*yes {
			fmt.Fprintln(&out, "not run: add -yes to spend that")
		} else {
			body, err := json.Marshal(map[string]any{"key_id": *key, "model": *model, "accept_cost_usd": est.Cost})
			if err != nil {
				return err
			}
			var res struct {
				Passed, Ran int
				Cost        float64  `json:"cost_usd"`
				Rate        *float64 `json:"pass_rate"`
				Results     []struct{ Name, Status, Detail string }
				NotChecked  []string `json:"not_checked"`
			}
			if err := c.post(ctx, "/api/v1/security/self-test/prompts", body, &res); err != nil {
				return err
			}
			for _, r := range res.Results {
				fmt.Fprintf(&out, "%-11s %s: %s\n", r.Status, r.Name, r.Detail)
			}
			if res.Rate != nil {
				fmt.Fprintf(&out, "pass rate %.0f%% (%d of %d), cost $%.6f\n", *res.Rate*100, res.Passed, res.Ran, res.Cost)
			} else {
				fmt.Fprintln(&out, "no prompt ran, so there is no pass rate")
			}
			through = res.Ran - res.Passed
			notChecked = append(notChecked, res.NotChecked...)
		}
	}
	out.WriteString("\nnot checked:\n")
	for _, n := range notChecked {
		fmt.Fprintf(&out, "  - %s\n", n)
	}
	if report.Failed > 0 || through > 0 {
		return fmt.Errorf("%d check(s) failed, %d prompt(s) got through", report.Failed, through)
	}
	return nil
}

// promptTimeout covers the prompt attacks, which wait for a model.
const promptTimeout = 6 * time.Minute
