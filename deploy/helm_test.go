package deploy

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// object is a rendered Kubernetes manifest.
type object = map[string]any

// helmTemplate renders the chart as release "z". The test is skipped without
// helm unless ZW_REQUIRE_HELM is set, so that make check stays Go-only.
func helmTemplate(t *testing.T, args ...string) (string, error) {
	t.Helper()
	bin, err := exec.LookPath("helm")
	if err != nil {
		if os.Getenv("ZW_REQUIRE_HELM") != "" {
			t.Fatal("ZW_REQUIRE_HELM is set and helm is not on PATH")
		}
		t.Skip("helm is not installed")
	}
	cmd := exec.CommandContext(t.Context(), bin, append([]string{"template", "z", "helm/zapway"}, args...)...) //nolint:gosec // fixed chart, test arguments
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", errors.New(stderr.String())
	}
	return stdout.String(), nil
}

// render returns the chart's objects keyed by "Kind/name".
func render(t *testing.T, args ...string) map[string]object {
	t.Helper()
	out, err := helmTemplate(t, append([]string{"--set", "secret.existingSecret=creds"}, args...)...)
	if err != nil {
		t.Fatalf("helm template: %v", err)
	}
	objs := map[string]object{}
	dec := yaml.NewDecoder(strings.NewReader(out))
	for {
		var o object
		if err := dec.Decode(&o); errors.Is(err, io.EOF) {
			return objs
		} else if err != nil {
			t.Fatalf("parse rendered YAML: %v", err)
		}
		if o != nil {
			objs[o["kind"].(string)+"/"+at(o, "metadata", "name").(string)] = o
		}
	}
}

// at walks nested maps and lists; a missing step yields nil.
func at(v any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, _ := v.(object)
			v = m[k]
		case int:
			l, _ := v.([]any)
			if k >= len(l) {
				return nil
			}
			v = l[k]
		}
	}
	return v
}

// flow renders v as compact YAML so that a test can compare it as text.
func flow(t *testing.T, v any) string {
	t.Helper()
	var n yaml.Node
	if err := n.Encode(v); err != nil {
		t.Fatal(err)
	}
	var walk func(*yaml.Node)
	walk = func(n *yaml.Node) {
		n.Style = yaml.FlowStyle
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(&n)
	b, err := yaml.Marshal(&n)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func TestHelmPodIsLockedDown(t *testing.T) {
	objs := render(t)
	dep := objs["Deployment/z-zapway"]
	pod := at(dep, "spec", "template", "spec")
	c := at(pod, "containers", 0)

	for name, got := range map[string]any{
		"replicas":        at(dep, "spec", "replicas"),
		"strategy":        at(dep, "spec", "strategy", "type"),
		"pod token":       at(pod, "automountServiceAccountToken"),
		"account token":   at(objs["ServiceAccount/z-zapway"], "automountServiceAccountToken"),
		"non-root":        at(pod, "securityContext", "runAsNonRoot"),
		"user":            at(pod, "securityContext", "runAsUser"),
		"seccomp":         at(pod, "securityContext", "seccompProfile", "type"),
		"read-only root":  at(c, "securityContext", "readOnlyRootFilesystem"),
		"escalation":      at(c, "securityContext", "allowPrivilegeEscalation"),
		"dropped caps":    at(c, "securityContext", "capabilities", "drop", 0),
		"admin Service":   at(objs["Service/z-zapway-admin"], "spec", "type"),
		"admin port name": at(objs["Service/z-zapway-admin"], "spec", "ports", 0, "targetPort"),
	} {
		want := map[string]any{
			"replicas": 1, "strategy": "Recreate", "pod token": false, "account token": false,
			"non-root": true, "user": 65532, "seccomp": "RuntimeDefault", "read-only root": true,
			"escalation": false, "dropped caps": "ALL", "admin Service": "ClusterIP", "admin port name": "admin",
		}[name]
		if got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	for _, r := range []string{"cpu", "memory"} {
		if at(c, "resources", "limits", r) == nil {
			t.Errorf("no %s limit", r)
		}
	}
	if ports := at(objs["Service/z-zapway"], "spec", "ports").([]any); len(ports) != 1 || at(ports, 0, "targetPort") != "data" {
		t.Errorf("data Service ports = %v, want the data port only", ports)
	}
	for k := range objs {
		if strings.HasPrefix(k, "Secret/") || strings.Contains(k, "Role") || strings.HasPrefix(k, "Ingress/") {
			t.Errorf("unexpected object by default: %s", k)
		}
	}
}

func TestHelmSecretsAndSettings(t *testing.T) {
	objs := render(t, "--set", "config.allowedPrivateHosts={ollama,10.0.0.0/24}",
		"--set", "config.allowedIdentityHosts={proxy.example.com}")
	env := map[string]any{}
	for _, e := range at(objs["Deployment/z-zapway"], "spec", "template", "spec", "containers", 0, "env").([]any) {
		env[at(e, "name").(string)] = e
	}
	for _, name := range []string{"GW_MASTER_KEY", "GW_MASTER_KEY_PREVIOUS", "GW_ADMIN_PASSWORD", "GW_DATABASE_URL"} {
		ref := at(env[name], "valueFrom", "secretKeyRef")
		if at(ref, "name") != "creds" || at(ref, "key") != name {
			t.Errorf("%s does not come from the Secret: %v", name, env[name])
		}
		if optional := at(ref, "optional") == true; optional == (name == "GW_MASTER_KEY") {
			t.Errorf("%s optional = %v", name, optional)
		}
	}
	for name, want := range map[string]string{
		"GW_ADMIN_ADDR":             ":8081",
		"GW_ALLOWED_PRIVATE_HOSTS":  "ollama,10.0.0.0/24",
		"GW_ALLOWED_IDENTITY_HOSTS": "proxy.example.com",
	} {
		if got := at(env[name], "value"); got != want {
			t.Errorf("%s = %v, want %q", name, got, want)
		}
	}
}

func TestHelmNetworkPolicy(t *testing.T) {
	policy := func(t *testing.T, args ...string) (ingress, egress string) {
		spec := at(render(t, args...)["NetworkPolicy/z-zapway"], "spec")
		if got := flow(t, at(spec, "policyTypes")); got != "[Ingress, Egress]" {
			t.Fatalf("policyTypes = %s", got)
		}
		return flow(t, at(spec, "ingress")), flow(t, at(spec, "egress"))
	}
	metadata := []string{"169.254.169.254", "169.254.169.252", "169.254.170.23", "fd00:ec2::"}

	t.Run("defaults", func(t *testing.T) {
		ingress, egress := policy(t)
		if strings.Contains(ingress, "8081") || !strings.Contains(ingress, "ingress-nginx") {
			t.Errorf("ingress = %s, want 8080 from ingress-nginx only", ingress)
		}
		for _, ip := range metadata {
			if strings.Contains(egress, ip) {
				t.Errorf("egress opens %s without a cloud identity mode", ip)
			}
		}
		if !strings.Contains(egress, "169.254.0.0/16") || !strings.Contains(egress, "10.0.0.0/8") {
			t.Errorf("egress does not exclude private and link-local ranges: %s", egress)
		}
	})
	t.Run("empty sources never mean everyone", func(t *testing.T) {
		ingress, _ := policy(t, "--set-json", "networkPolicy.ingress.data.from=[]")
		if ingress != "[]" {
			t.Errorf("ingress = %s, want no rules", ingress)
		}
	})
	t.Run("aws", func(t *testing.T) {
		_, egress := policy(t, "--set", "networkPolicy.egress.cloudIdentity.aws=true")
		if !strings.Contains(egress, "169.254.170.23/32") || strings.Contains(egress, "169.254.169.252") {
			t.Errorf("egress = %s", egress)
		}
	})
	t.Run("google", func(t *testing.T) {
		_, egress := policy(t, "--set", "networkPolicy.egress.cloudIdentity.google=true")
		if !strings.Contains(egress, "169.254.169.252/32") || strings.Contains(egress, "169.254.170.23") {
			t.Errorf("egress = %s", egress)
		}
	})
}

func TestHelmIngressNeverRoutesToAdmin(t *testing.T) {
	ing := render(t, "--set", "ingress.enabled=true", "--set", "ingress.hosts={a.example.com,b.example.com}")["Ingress/z-zapway"]
	var backends []string
	for _, r := range at(ing, "spec", "rules").([]any) {
		backends = append(backends, flow(t, at(r, "http", "paths", 0, "backend", "service")))
	}
	if want := "{name: z-zapway, port: {name: data}}"; !slices.Equal(backends, []string{want, want}) {
		t.Errorf("ingress backends = %v", backends)
	}
}

func TestHelmRefusesUnsafeValues(t *testing.T) {
	const secret = "secret.existingSecret=creds"
	for name, tc := range map[string]struct{ args, want string }{
		"no secret":              {"replicaCount=1", "secret.existingSecret is required"},
		"two replicas on SQLite": {secret + ",replicaCount=2", "replicaCount must be 1"},
		"no memory limit":        {secret + ",resources.limits.memory=null", "resources.limits.memory is required"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := helmTemplate(t, "--set", tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}
