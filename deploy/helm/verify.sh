#!/usr/bin/env bash
# Installs the chart on a throwaway kind cluster and proves the pod is locked
# down: an unlisted pod cannot reach the admin port, and the gateway cannot
# reach anything its NetworkPolicy does not list. Run by the CI helm job.
#
# Needs a kind cluster (KIND_CLUSTER, default zapway) with the image
# zapway/gateway:dev loaded, plus kubectl and helm. It only ever talks to the
# context kind-$KIND_CLUSTER, so it cannot touch another cluster.
set -euo pipefail
umask 077

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ctx="kind-${KIND_CLUSTER:-zapway}"
# curlimages/curl 8.24.0
curl_image="curlimages/curl@sha256:7e4453d5b75226300a567e6b7b865d8c0da503d1550bbf5cd57849d69c8d9d4c"

k() { kubectl --context "$ctx" "$@"; }
die() { printf 'verify: FAIL: %s\n' "$*" >&2; exit 1; }
pass() { printf 'verify: ok: %s\n' "$*"; }

k cluster-info >/dev/null || die "no cluster behind context $ctx"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
{
  echo "GW_MASTER_KEY=$(head -c 32 /dev/urandom | base64)"
  echo "GW_ADMIN_EMAIL=admin@zapway.local"
  echo "GW_ADMIN_PASSWORD=$(head -c 18 /dev/urandom | base64 | tr '+/' '-_')"
} >"$tmp/secret.env"
cat >"$tmp/values.yaml" <<'YAML'
networkPolicy:
  ingress:
    admin:
      from:
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: clients
          podSelector:
            matchLabels:
              zapway.test/admin: "true"
YAML

for ns in zapway clients ingress-nginx; do k create namespace "$ns" >/dev/null; done
k -n zapway create secret generic zapway --from-env-file="$tmp/secret.env" >/dev/null
helm --kube-context "$ctx" install zapway "$here/zapway" -n zapway -f "$tmp/values.yaml" \
  --set secret.existingSecret=zapway \
  --set image.repository=zapway/gateway --set image.tag=dev --set image.pullPolicy=Never \
  --wait --timeout 3m
pass "chart installed and the gateway is ready"

# start NAMESPACE NAME [LABELS] runs an idle pod that has curl.
start() {
  k -n "$1" run "$2" --image="$curl_image" --restart=Never ${3:+--labels="$3"} \
    --command -- sleep 3600 >/dev/null
  k -n "$1" wait --for=condition=Ready "pod/$2" --timeout=2m >/dev/null
}

# probe NAMESPACE POD URL sets code (HTTP status) and rc (curl's exit status).
probe() {
  rc=0
  code="$(k -n "$1" exec "$2" -- curl -s -o /dev/null -w '%{http_code}' \
    --connect-timeout 5 --max-time 8 "$3")" || rc=$?
}

# reaches retries while the pod's rules are still being programmed.
reaches() {
  for _ in $(seq 1 20); do
    probe "$1" "$2" "$3"
    [[ $rc -eq 0 && $code == 200 ]] && { pass "$1/$2 reaches $3"; return; }
    sleep 2
  done
  die "$1/$2 cannot reach $3 (curl exit $rc, HTTP $code)"
}

# blocked needs three refusals in a row: a dropped (28) or rejected (7)
# connection. Anything else, a DNS failure included, is not proof.
blocked() {
  local denied=0
  for _ in $(seq 1 20); do
    probe "$1" "$2" "$3"
    if [[ $rc -eq 28 || $rc -eq 7 ]]; then denied=$((denied + 1)); else denied=0; sleep 2; fi
    [[ $denied -ge 3 ]] && { pass "$1/$2 is blocked from $3"; return; }
  done
  die "$1/$2 is not blocked from $3 (curl exit $rc, HTTP $code)"
}

start clients allowed zapway.test/admin=true
start clients denied
start ingress-nginx proxy

admin=http://zapway-admin.zapway.svc.cluster.local:8081/healthz
data=http://zapway.zapway.svc.cluster.local:8080/healthz
pod_ip="$(k -n zapway get pod -l app.kubernetes.io/instance=zapway -o jsonpath='{.items[0].status.podIP}')"

# Positive controls first: a block only means something if the port answers.
reaches clients allowed "$admin"
reaches ingress-nginx proxy "$data"

blocked clients denied "$admin"
blocked clients denied "http://$pod_ip:8081/healthz"
blocked clients denied "$data"
blocked ingress-nginx proxy "$admin"
blocked clients allowed "$data"

# The admin port is still up after the refusals.
reaches clients allowed "$admin"

if k -n zapway get pod -l app.kubernetes.io/instance=zapway -o yaml | grep -q 'serviceaccount'; then
  die "the gateway pod has a Kubernetes API token mounted"
fi
pass "the gateway pod has no API token"

# Egress. A pod with the gateway's labels gets the gateway's rules. It goes
# last, because the Services select it too.
start zapway egress "app.kubernetes.io/name=zapway,app.kubernetes.io/instance=zapway"
dns_metrics=http://kube-dns.kube-system.svc.cluster.local:9153/metrics
reaches clients denied "$dns_metrics"
# The name must resolve (DNS is allowed) and the port must not connect.
blocked zapway egress "$dns_metrics"

echo "verify: the chart installs and the admin port is closed to unlisted pods"
