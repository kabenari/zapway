# zapway Helm chart

## Install

```bash
kubectl create namespace zapway
(umask 077; printf 'GW_MASTER_KEY=%s\nGW_ADMIN_EMAIL=%s\nGW_ADMIN_PASSWORD=%s\n' \
  "$(openssl rand -base64 32)" "you@example.com" "$(openssl rand -base64 24)" > zapway.env)
kubectl -n zapway create secret generic zapway --from-env-file=zapway.env
helm install zapway deploy/helm/zapway -n zapway --set secret.existingSecret=zapway
kubectl -n zapway port-forward svc/zapway-admin 8081:8081
```

Keep `zapway.env` somewhere safe and then delete the local copy: without
`GW_MASTER_KEY` the stored provider credentials cannot be read.

## One replica

Keep `replicaCount: 1`. Replicas share the database but not their counters:

- rate limits and login throttling apply per replica, so N replicas allow N
  times the limit;
- budgets are not safe: each replica counts only its own spend and overwrites
  the stored total, so N replicas can spend N times a budget;
- admin sessions and circuit breaker state are per replica.

For the same reason the Deployment uses `Recreate`, so an upgrade has a short
gap instead of two pods at once. The chart refuses more than one replica with the
SQLite volume. With Postgres (`GW_DATABASE_URL` in the Secret,
`persistence.enabled=false`) it allows more; read the limits above first.

## Secrets

The chart creates no Secret. `secret.existingSecret` names one holding
`GW_MASTER_KEY` and optionally `GW_MASTER_KEY_PREVIOUS`, `GW_ADMIN_EMAIL`,
`GW_ADMIN_PASSWORD`, `GW_DATABASE_URL`, `GW_LOG_DATABASE_URL`,
`GW_METRICS_TOKEN`. Changing the Secret needs
`kubectl rollout restart deployment/<release>`.

Anyone who can read Secrets or exec into pods in this namespace can get the
master key. Give `get`/`list`/`watch` on `secrets` and `create` on `pods/exec`
only to operators, or run zapway in a namespace of its own.

To rotate the master key, add the new key as `GW_MASTER_KEY` and the old one as
`GW_MASTER_KEY_PREVIOUS`, restart, run
`kubectl exec deploy/<release> -- /gateway -reencrypt-credentials`, then remove
`GW_MASTER_KEY_PREVIOUS` and restart.

## Network policy

Your network plugin must enforce NetworkPolicy, or these rules do nothing.

| Direction | Allowed by default | Change with |
|---|---|---|
| to 8080 | the `ingress-nginx` namespace | `networkPolicy.ingress.data.from` |
| to 8081 | nobody (`kubectl port-forward` still works) | `networkPolicy.ingress.admin.from` |
| out | DNS in `kube-system`; TCP 443 on public addresses | `networkPolicy.egress.*` |

Set `data.from` to your ingress controller, and add the clients that call the
gateway from inside the cluster. A NetworkPolicy cannot name hosts, so port 443
is open to any public address.

The database and other private targets need a rule. An in-cluster provider also
needs its host name in `config.allowedPrivateHosts`:

```yaml
config:
  allowedPrivateHosts: [ollama.ai.svc.cluster.local]
networkPolicy:
  egress:
    extra:
      - to: [{ipBlock: {cidr: 10.20.0.5/32}}]   # Postgres
        ports: [{protocol: TCP, port: 5432}]
      - to:
          - namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: ai}}
            podSelector: {matchLabels: {app: ollama}}
        ports: [{protocol: TCP, port: 11434}]
```

A cluster using NodeLocal DNSCache must also list its address in
`networkPolicy.egress.dns.to`.

## Cloud identity

Node-local credential endpoints are closed. Open them only for the AWS IAM role
or Google ADC auth modes:

- `networkPolicy.egress.cloudIdentity.aws=true`: instance metadata and the EKS
  Pod Identity agent. IAM roles for service accounts need neither, only
  `serviceAccount.annotations`.
- `networkPolicy.egress.cloudIdentity.google=true`: GKE Workload Identity and
  the metadata server.

Instance metadata also hands out the node's own role, so prefer a per-pod
identity and limit what the node role can do. Azure managed identity needs an
`egress.extra` rule for `169.254.169.254/32` port 80.
