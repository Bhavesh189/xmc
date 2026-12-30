<!--
Copyright 2026 Google LLC

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
-->

# Ingestion Gateway Component Blueprint (`stable-2026b`, `0.2.0`)

This Helm sub-chart (`deploy/profiles/stable-2026b/components/ingestion-gateway/`) is forked from [`stable-2026a`](../../../stable-2026a/components/ingestion-gateway/README.md) (`0.1.0`) and embedded directly in `xmc-bridge` (`deploy/profiles/stable-2026b/charts.go`). It adds Bearer JWT authentication (`requireAuth`) and opt-in external GKE Gateway exposure (`templates/httproute.yaml`) so remote MultiKueue worker pods across separate VPCs or GCP projects can push metrics to `https://metrics-ingest.<domain>/api/v1/metrics`.

## Delta from `stable-2026a` (`0.1.0` → `0.2.0`)

All base blueprint contract fields, `Deployment`, `Service`, `HPA`, `Role`/`RoleBinding`, and in-cluster `NetworkPolicy` behavior remain identical to [`stable-2026a`](../../../stable-2026a/components/ingestion-gateway/README.md). This profile adds the following opt-in parameters (all defaulting to off):

| Parameter | Default | Target Resource / Env | Description |
| :--- | :--- | :--- | :--- |
| `parameters.requireAuth` | `false` | `-require_auth=true` arg, `xmc.google.com/metrics-auth: "true"` pod label, `INGESTION_REQUIRE_AUTH`, `JWT_SECRET_FILE`, `auth-secrets` volume | Enables CLI-audience JWT verification on `POST /api/v1/metrics` and mounts only the `jwt-secret` key at `/etc/auth-secrets/jwt-secret`. Passing `-require_auth=true` ensures older pinned images exit instead of silently ignoring auth. |
| `parameters.jwtSecretName` | `""` | `auth-secrets` volume `secretName` | Explicit Kubernetes Secret containing `jwt-secret`. When empty, mounts `gcp-jwt-secret-provider` via Secrets Store CSI if `parameters.secretsCsiEnabled` is `true`, otherwise mounts `backend-oauth-secrets`. |
| `parameters.secretsCsiEnabled` | `false` | `auth-secrets` CSI volume (`gcp-jwt-secret-provider`) | Mounts the dedicated `gcp-jwt-secret-provider` Secrets Store CSI volume (containing only `jwt-secret`) directly when `jwtSecretName` is empty. Requires `parameters.gcpServiceAccount` or `parameters.serviceAccountName` with Secret Manager access. |
| `parameters.gcpServiceAccount` | `""` | `ServiceAccount/ingestion-gateway-service-account` Workload Identity annotation | Google Service Account email (`iam.gke.io/gcp-service-account`) for `ingestion-gateway-service-account` when `serviceAccountName` is not overridden (required for CSI Secret Manager access unless `serviceAccountName` names a pre-bound SA). |
| `parameters.gatewayEnabled` | `false` | `templates/httproute.yaml` guard | Renders dedicated `Service` (`ingestion-gateway-external-service` selecting `xmc.google.com/metrics-auth: "true"`), `HTTPRoute` (`metrics-ingest-route`), `HealthCheckPolicy` (`ingestion-gateway-hc-policy` probing `/readyz`), and additive `NetworkPolicy` (`ingestion-gateway-external-lb-network-policy`). |
| `parameters.gatewayName` | `"xmc-gateway"` | `HTTPRoute.spec.parentRefs[0].name` | Target GKE `Gateway` name (`sectionName: https`). |
| `parameters.gatewayHostname` | `""` | `HTTPRoute.spec.hostnames[0]` | Required external hostname (e.g. `metrics-ingest.<env>.<domain>`). Must be non-empty (after trimming) when `gatewayEnabled=true`. |
| `parameters.gatewayLbProxyCidrs` | `"130.211.0.0/22,35.191.0.0/16"` | `NetworkPolicy.spec.ingress[0].from` | Comma-separated Load Balancer / GFE health-check proxy CIDRs allowed to reach the gateway port. For regional or internal Gateway classes, **add** your proxy-only subnet to the default ranges (`130.211.0.0/22,35.191.0.0/16`) rather than replacing them, so load balancer health checks are not blocked. |

## Fail-Closed Guards & Operational Caveats

When `gatewayEnabled` is `true` (and workload rendering is active via `deployWorkload: true` or `ingestionGatewayDeployment.enabled: true`), `templates/httproute.yaml` refuses to render (`fail`) unless:

1. `requireAuth` is `true` (parsed by the shared `ingestion-gateway.requireAuth` helper in `_helpers.tpl` used by both `deployment.yaml` and `httproute.yaml`),
2. `gatewayHostname` is non-empty after trimming whitespace, and
3. `gatewayLbProxyCidrs` contains at least one non-empty CIDR entry.

To prevent unauthenticated pods from ever serving traffic behind `metrics-ingest-route` (for example, when an older image is pinned or the JWT Secret is missing during a rolling update), `deployment.yaml` passes `-require_auth=true` as a container argument and stamps `xmc.google.com/metrics-auth: "true"` on pods only when `requireAuth` is `true`. `metrics-ingest-route` and `ingestion-gateway-hc-policy` target the dedicated `ingestion-gateway-external-service`, which selects `xmc.google.com/metrics-auth: "true"`.

> [!WARNING]
> **Worker tokens & ESS scope**: `requireAuth: true` enforces Bearer JWT authentication on **all** `POST /api/v1/metrics` requests, including in-cluster workers. **No job receives an auto-injected worker token today** (neither short jobs nor jobs exceeding `12h`): training jobs without `XMC_API_KEY` will receive `401 Unauthorized` and drop metric batches (jobs continue running, but charts will be missing). In addition, any CLI token (`oauth2.CLIAudience`) placed on a worker pod is **also accepted by ESS** until a dedicated metrics-only audience and automatic worker token minting/injection/refresh are implemented (tracked under `b/565292254`).

> [!WARNING]
> **Rollback procedure**: Before rolling back the main XMC chart or switching `xmc-profile` back to `stable-2026a`, set `parameters.gatewayEnabled: "false"` first and wait for `xmc-bridge` to reconcile and delete `metrics-ingest-route`, `ingestion-gateway-hc-policy`, `ingestion-gateway-external-service`, and `ingestion-gateway-external-lb-network-policy`. Rolling back with `gatewayEnabled: true` can leave the external route orphaned if the older `xmc-bridge-role` lacks permission to delete Gateway API objects.
