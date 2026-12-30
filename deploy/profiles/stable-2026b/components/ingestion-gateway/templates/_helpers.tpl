# Copyright 2026 Google LLC
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

{{/*
Resolve the container image for ingestion-gateway:
1. Explicit .Values.ingestionGatewayDeployment.image or .Values.parameters.image (appending tag only if untagged and not a digest)
2. (.Values.ingestionGatewayDeployment.imageRepository | .Values.parameters.imageRepository | .Values.image.repository) with (.Values.global.imageTag | .Values.imageTag | .Values.image.tag | "latest")
*/}}
{{- define "ingestion-gateway.image" -}}
{{- $ig := .Values.ingestionGatewayDeployment | default dict -}}
{{- $params := .Values.parameters | default dict -}}
{{- $imgCfg := .Values.image | default dict -}}
{{- $global := .Values.global | default dict -}}
{{- $tag := $global.imageTag | default .Values.imageTag | default $imgCfg.tag | default "latest" -}}
{{- $repo := $ig.imageRepository | default $params.imageRepository | default $imgCfg.repository | default "us-docker.pkg.dev/xmc-prod/xmc/ingestion-gateway" -}}
{{- $explicitImg := $ig.image | default $params.image -}}
{{- if $explicitImg -}}
  {{- $igImg := $explicitImg | toString -}}
  {{- if or (contains "@sha256:" $igImg) (regexMatch ":[^:/]+$" $igImg) -}}
    {{- $igImg -}}
  {{- else -}}
    {{- printf "%s:%s" $igImg $tag -}}
  {{- end -}}
{{- else -}}
  {{- printf "%s:%s" $repo $tag -}}
{{- end -}}
{{- end -}}

{{/*
Single source of truth for whether Bearer JWT authentication is enabled on ingestion-gateway.
Shared by templates/deployment.yaml and templates/httproute.yaml so the pod auth configuration
and the fail-closed external route guard can never disagree.
Accepts boolean true, "true" (case-insensitive, surrounding whitespace ignored), or "1".
*/}}
{{- define "ingestion-gateway.requireAuth" -}}
{{- $ig := .Values.ingestionGatewayDeployment | default dict -}}
{{- $params := .Values.parameters | default dict -}}
{{- $raw := "false" -}}
{{- if and (hasKey $ig "requireAuth") (not (kindIs "invalid" $ig.requireAuth)) (ne ($ig.requireAuth | toString | trim) "") -}}
  {{- $raw = ($ig.requireAuth | toString | lower | trim) -}}
{{- else if and (hasKey $params "requireAuth") (not (kindIs "invalid" $params.requireAuth)) (ne ($params.requireAuth | toString | trim) "") -}}
  {{- $raw = ($params.requireAuth | toString | lower | trim) -}}
{{- end -}}
{{- if or (eq $raw "true") (eq $raw "1") -}}true{{- else -}}false{{- end -}}
{{- end -}}

{{/*
Whether Secrets Store CSI Driver is enabled for mounting the JWT secret directly from GCP Secret Manager.
Accepts boolean true, "true" (case-insensitive, surrounding whitespace ignored), or "1".
*/}}
{{- define "ingestion-gateway.secretsCsiEnabled" -}}
{{- $ig := .Values.ingestionGatewayDeployment | default dict -}}
{{- $params := .Values.parameters | default dict -}}
{{- $raw := "false" -}}
{{- if and (hasKey $ig "secretsCsiEnabled") (not (kindIs "invalid" $ig.secretsCsiEnabled)) (ne ($ig.secretsCsiEnabled | toString | trim) "") -}}
  {{- $raw = ($ig.secretsCsiEnabled | toString | lower | trim) -}}
{{- else if and (hasKey $params "secretsCsiEnabled") (not (kindIs "invalid" $params.secretsCsiEnabled)) (ne ($params.secretsCsiEnabled | toString | trim) "") -}}
  {{- $raw = ($params.secretsCsiEnabled | toString | lower | trim) -}}
{{- end -}}
{{- if or (eq $raw "true") (eq $raw "1") -}}true{{- else -}}false{{- end -}}
{{- end -}}

{{/*
Trimmed Google Service Account email for Workload Identity (empty string when unset).
*/}}
{{- define "ingestion-gateway.gcpServiceAccount" -}}
{{- $ig := .Values.ingestionGatewayDeployment | default dict -}}
{{- $params := .Values.parameters | default dict -}}
{{- ($ig.gcpServiceAccount | default $params.gcpServiceAccount | default .Values.gcpServiceAccount | default "") | toString | trim -}}
{{- end -}}

{{/*
Resolved Kubernetes ServiceAccount name for ingestion-gateway pods and RoleBinding.
Uses an explicit override if provided, otherwise "ingestion-gateway-service-account" when
CSI or Workload Identity is configured, otherwise .Values.serviceAccountName ("default").
*/}}
{{- define "ingestion-gateway.serviceAccountName" -}}
{{- $ig := .Values.ingestionGatewayDeployment | default dict -}}
{{- $params := .Values.parameters | default dict -}}
{{- $explicitSa := ($ig.serviceAccountName | default $params.serviceAccountName | default "") | toString | trim -}}
{{- $gcpSa := include "ingestion-gateway.gcpServiceAccount" . | trim -}}
{{- $csiEnabled := eq (include "ingestion-gateway.secretsCsiEnabled" .) "true" -}}
{{- if ne $explicitSa "" -}}
  {{- $explicitSa -}}
{{- else if or $csiEnabled (ne $gcpSa "") -}}
  {{- "ingestion-gateway-service-account" -}}
{{- else -}}
  {{- (.Values.serviceAccountName | default "default") | toString -}}
{{- end -}}
{{- end -}}
