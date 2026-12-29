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
| `parameters.requireAuth` | `false` | `INGESTION_REQUIRE_AUTH`, `JWT_SECRET_FILE`, `auth-secrets` volume | Enables CLI-audience JWT verification on `POST /api/v1/metrics` and mounts only the `jwt-secret` key at `/etc/auth-secrets/jwt-secret`. |
| `parameters.jwtSecretName` | `""` | `auth-secrets` volume `secretName` | Explicit Kubernetes Secret containing `jwt-secret`. When empty, defaults to `backend-jwt-secrets` if `secretsCsiEnabled`/`secrets.csi.enabled` is `true`, otherwise `backend-oauth-secrets`. |
| `parameters.secretsCsiEnabled` / `secrets.csi.enabled` | `false` | Default JWT secret selection | Selects `backend-jwt-secrets` (projected by the main XMC chart's `SecretProviderClass`) instead of `backend-oauth-secrets` when `jwtSecretName` is empty. |
| `parameters.gatewayEnabled` | `false` | `templates/httproute.yaml` guard | Renders `HTTPRoute` (`metrics-ingest-route`), `HealthCheckPolicy` (`ingestion-gateway-hc-policy` probing `/readyz`), and additive `NetworkPolicy` (`ingestion-gateway-external-lb-network-policy`). |
| `parameters.gatewayName` | `"xmc-gateway"` | `HTTPRoute.spec.parentRefs[0].name` | Target GKE `Gateway` name (`sectionName: https`). |
| `parameters.gatewayHostname` | `""` | `HTTPRoute.spec.hostnames[0]` | Required external hostname (e.g. `metrics-ingest.<env>.<domain>`). Must be non-empty (after trimming) when `gatewayEnabled=true`. |
| `parameters.gatewayLbProxyCidrs` | `"130.211.0.0/22,35.191.0.0/16"` | `NetworkPolicy.spec.ingress[0].from` | Comma-separated Load Balancer / GFE health-check proxy CIDRs allowed to reach the gateway port. Override for regional or internal Gateway classes using a proxy-only subnet. |

## Fail-Closed Guards

When `gatewayEnabled` is `true` (and workload rendering is active via `deployWorkload: true` or `ingestionGatewayDeployment.enabled: true`), `templates/httproute.yaml` refuses to render (`fail`) unless:

1. `requireAuth` is `true` (preventing unauthenticated internet exposure of `/api/v1/metrics`), and
2. `gatewayHostname` is non-empty after trimming whitespace (preventing the route from attaching to every hostname on the Gateway).
