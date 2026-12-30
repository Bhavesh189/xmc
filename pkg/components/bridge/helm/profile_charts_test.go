// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package helm

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/go-cmp/cmp"
	"gopkg.in/yaml.v3"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"

	"xmanager_cloud/internal/logging"
)

// testProfileCharts returns the embedded default profile plus a "stable-test" profile whose ingestion-gateway chart is
// named chartName.
func testProfileCharts(chartName string) ProfileCharts {
	return ProfileCharts{
		DefaultProfile: defaultProfileCharts[DefaultProfile],
		"stable-test": fstest.MapFS{
			"components/ingestion-gateway/Chart.yaml": {Data: []byte("apiVersion: v2\nname: " + chartName + "\nversion: 0.1.0\n")},
		},
	}
}

func TestProfileChartsResolve(t *testing.T) {
	charts := testProfileCharts("ingestion-gateway-test")
	tests := []struct {
		name     string
		profile  string
		want     string
		wantWarn bool
	}{
		{name: "missing label", profile: "", want: DefaultProfile},
		{name: "default profile", profile: DefaultProfile, want: DefaultProfile},
		{name: "registered profile", profile: "stable-test", want: "stable-test"},
		{name: "unknown profile", profile: "stable-2099z", want: DefaultProfile, wantWarn: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			ctx := logging.WithLogger(context.Background(), slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
			if got := charts.resolve(ctx, tc.profile); got != tc.want {
				t.Errorf("resolve(%q) = %q, want %q", tc.profile, got, tc.want)
			}
			if got := charts.lookup(tc.profile); got != tc.want {
				t.Errorf("lookup(%q) = %q, want %q", tc.profile, got, tc.want)
			}
			if gotWarn := strings.Contains(buf.String(), "label="+tc.profile); gotWarn != tc.wantWarn {
				t.Errorf("resolve(%q) logged WARN with the raw label = %v, want %v (logs: %q)", tc.profile, gotWarn, tc.wantWarn, buf.String())
			}
		})
	}
}

func TestProfileChartsComponentChart(t *testing.T) {
	charts := testProfileCharts("ingestion-gateway-test")
	charts["stable-metadata-only"] = fstest.MapFS{}
	tests := []struct {
		name         string
		profile      string
		component    string
		chartVersion string
		wantChart    string // empty means no embedded chart
		wantErr      bool
	}{
		{name: "default profile embeds ingestion-gateway", profile: DefaultProfile, component: "ingestion-gateway", wantChart: "ingestion-gateway"},
		{name: "registered profile embeds its own chart", profile: "stable-test", component: "ingestion-gateway", wantChart: "ingestion-gateway-test"},
		{name: "metadata-only entry falls back to the default profile", profile: "stable-metadata-only", component: "ingestion-gateway", wantChart: "ingestion-gateway"},
		{name: "fallback with matching chartVersion", profile: "stable-metadata-only", component: "ingestion-gateway", chartVersion: "0.1.0", wantChart: "ingestion-gateway"},
		{name: "fallback with mismatched chartVersion fails", profile: "stable-metadata-only", component: "ingestion-gateway", chartVersion: "0.2.0", wantErr: true},
		{name: "own chart ignores chartVersion", profile: "stable-test", component: "ingestion-gateway", chartVersion: "9.9.9", wantChart: "ingestion-gateway-test"},
		{name: "default profile ignores chartVersion", profile: DefaultProfile, component: "ingestion-gateway", chartVersion: "9.9.9", wantChart: "ingestion-gateway"},
		{name: "component without embedded chart", profile: DefaultProfile, component: "ray-operator"},
		{name: "component without chart in either profile", profile: "stable-metadata-only", component: "ray-operator"},
		{name: "path traversal component", profile: DefaultProfile, component: "../ingestion-gateway"},
		{name: "empty component", profile: DefaultProfile, component: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ch, err := charts.componentChart(tc.profile, tc.component, tc.chartVersion)
			if (err != nil) != tc.wantErr {
				t.Fatalf("componentChart(%q, %q, %q) error = %v, wantErr %v", tc.profile, tc.component, tc.chartVersion, err, tc.wantErr)
			}
			got := ""
			if ch != nil {
				got = ch.Name()
			}
			if got != tc.wantChart {
				t.Errorf("componentChart(%q, %q, %q) chart = %q, want %q", tc.profile, tc.component, tc.chartVersion, got, tc.wantChart)
			}
		})
	}
}

// TestDefaultProfileCharts checks the embedded registry: stable-2026b is known and embeds both hpo
// and ingestion-gateway; stable-2026a does not ship hpo.
func TestDefaultProfileCharts(t *testing.T) {
	if got := defaultProfileCharts.resolve(context.Background(), "stable-2026b"); got != "stable-2026b" {
		t.Errorf("resolve(stable-2026b) = %q, want stable-2026b", got)
	}
	tests := []struct {
		profile   string
		component string
		wantChart string // empty means no embedded chart
	}{
		{profile: "stable-2026b", component: "ingestion-gateway", wantChart: "ingestion-gateway"},
		{profile: "stable-2026b", component: "hpo", wantChart: "hpo"},
		{profile: DefaultProfile, component: "hpo"},
	}
	for _, tc := range tests {
		ch, err := defaultProfileCharts.componentChart(tc.profile, tc.component, "0.1.0")
		got := ""
		if ch != nil {
			got = ch.Name()
		}
		if err != nil || got != tc.wantChart {
			t.Errorf("componentChart(%s, %s) = %q, %v; want chart %q", tc.profile, tc.component, got, err, tc.wantChart)
		}
	}
}

// TestDefaultProfileCharts_Stable2026bHPORendersWorkload renders the hpo chart that stable-2026b embeds as the
// xmc-cmp-hpo release: the workload renders and the Component CR does not.
func TestDefaultProfileCharts_Stable2026bHPORendersWorkload(t *testing.T) {
	ch, err := defaultProfileCharts.componentChart("stable-2026b", "hpo", "")
	if err != nil || ch == nil {
		t.Fatalf("componentChart(stable-2026b, hpo) = %v, %v; want the embedded hpo chart", ch, err)
	}
	releaseOpts := chartutil.ReleaseOptions{Name: "xmc-cmp-hpo", Namespace: "xmc", Revision: 1, IsInstall: true}
	vals, err := chartutil.ToRenderValues(ch, map[string]any{
		"hpoDeployment": map[string]any{
			"enabled":     true,
			"redisAddr":   "redis-service:6379",
			"essAddr":     "grpc-service:50051",
			"essAudience": "test-ess-audience",
		},
	}, releaseOpts, nil)
	if err != nil {
		t.Fatalf("ToRenderValues(xmc-cmp-hpo) failed: %v", err)
	}
	rendered, err := engine.Render(ch, vals)
	if err != nil {
		t.Fatalf("engine.Render(xmc-cmp-hpo) failed: %v", err)
	}
	if got := strings.TrimSpace(rendered["hpo/templates/component.yaml"]); got != "" {
		t.Errorf("xmc-cmp-hpo rendered component.yaml = %q, want empty (guarded by not hasPrefix xmc-cmp-)", got)
	}
	if got := rendered["hpo/templates/deployment.yaml"]; !strings.Contains(got, "name: xmc-study-controller") {
		t.Errorf("xmc-cmp-hpo rendered deployment.yaml = %q, want the xmc-study-controller Deployment", got)
	}
	if got := rendered["hpo/templates/rbac.yaml"]; !strings.Contains(got, "name: xmc-study-controller-components-reader") {
		t.Errorf("xmc-cmp-hpo rendered rbac.yaml = %q, want xmc-study-controller-components-reader Role", got)
	}
}

func TestDefaultProfileCharts_Stable2026bIngestionGatewayRendersWorkload(t *testing.T) {
	ch, err := defaultProfileCharts.componentChart("stable-2026b", "ingestion-gateway", "")
	if err != nil || ch == nil {
		t.Fatalf("componentChart(stable-2026b, ingestion-gateway) = %v, %v; want embedded chart", ch, err)
	}
	releaseOpts := chartutil.ReleaseOptions{Name: "xmc-cmp-ingestion-gateway", Namespace: "xmc", Revision: 1, IsInstall: true}
	render := func(overrides map[string]any) (map[string]string, error) {
		vals, err := chartutil.ToRenderValues(ch, overrides, releaseOpts, nil)
		if err != nil {
			return nil, err
		}
		return engine.Render(ch, vals)
	}

	t.Run("deployWorkload false omits httproute and deployment even when gatewayEnabled true", func(t *testing.T) {
		rendered, err := render(map[string]any{
			"deployWorkload": false,
			"parameters": map[string]any{
				"gatewayEnabled":  true,
				"requireAuth":     true,
				"gatewayHostname": "metrics-ingest.prod.example.com",
			},
		})
		if err != nil {
			t.Fatalf("render failed: %v", err)
		}
		if got := strings.TrimSpace(rendered["ingestion-gateway/templates/httproute.yaml"]); got != "" {
			t.Errorf("expected empty httproute.yaml when deployWorkload=false, got:\n%s", got)
		}
		if got := rendered["ingestion-gateway/templates/deployment.yaml"]; strings.Contains(got, "kind:") {
			t.Errorf("expected no workload resources in deployment.yaml when deployWorkload=false, got:\n%s", got)
		}
	})

	t.Run("explicit gatewayEnabled false omits httproute", func(t *testing.T) {
		rendered, err := render(map[string]any{
			"deployWorkload": true,
			"parameters":     map[string]any{"gatewayEnabled": false},
		})
		if err != nil {
			t.Fatalf("render failed: %v", err)
		}
		if got := strings.TrimSpace(rendered["ingestion-gateway/templates/httproute.yaml"]); got != "" {
			t.Errorf("expected empty httproute.yaml when parameters.gatewayEnabled=false, got:\n%s", got)
		}
		dep := rendered["ingestion-gateway/templates/deployment.yaml"]
		for _, forbidden := range []string{"-require_auth=true", `xmc.google.com/metrics-auth: "true"`} {
			if strings.Contains(dep, forbidden) {
				t.Errorf("deployment.yaml should omit %q when requireAuth=false:\n%s", forbidden, dep)
			}
		}
	})

	t.Run("gatewayEnabled true without requireAuth fails closed", func(t *testing.T) {
		_, err := render(map[string]any{
			"ingestionGatewayDeployment": map[string]any{
				"enabled":         true,
				"gatewayEnabled":  true,
				"requireAuth":     false,
				"gatewayHostname": "metrics-ingest.prod.example.com",
			},
		})
		if err == nil || !strings.Contains(err.Error(), "requires requireAuth=true") {
			t.Fatalf("expected fail-closed requireAuth error, got: %v", err)
		}
	})

	t.Run("gatewayEnabled true with empty or whitespace gatewayHostname fails closed", func(t *testing.T) {
		for _, host := range []string{"", "   "} {
			_, err := render(map[string]any{
				"ingestionGatewayDeployment": map[string]any{
					"enabled":         true,
					"gatewayEnabled":  true,
					"requireAuth":     true,
					"gatewayHostname": host,
				},
			})
			if err == nil || !strings.Contains(err.Error(), "requires a valid gatewayHostname") {
				t.Fatalf("host=%q: expected fail-closed gatewayHostname error, got: %v", host, err)
			}
		}
	})

	t.Run("gatewayEnabled true with requireAuth true renders auth-labeled external service, route, policy, and jwt secret", func(t *testing.T) {
		rendered, err := render(map[string]any{
			"ingestionGatewayDeployment": map[string]any{
				"enabled":         true,
				"gatewayEnabled":  true,
				"requireAuth":     true,
				"gatewayName":     "   ",
				"gatewayHostname": " metrics-ingest.prod.example.com ",
			},
		})
		if err != nil {
			t.Fatalf("render failed: %v", err)
		}
		docs := parseRenderedManifests(t, rendered)

		svc := findManifest(t, docs, "Service", "ingestion-gateway-external-service")
		wantSvcSpec := map[string]any{
			"type": "ClusterIP",
			"selector": map[string]any{
				"app":                         "ingestion-gateway",
				"xmc.google.com/metrics-auth": "true",
			},
			"ports": []any{
				map[string]any{
					"port":       8080,
					"name":       "http-port",
					"targetPort": "http-port",
				},
			},
		}
		if diff := cmp.Diff(wantSvcSpec, svc["spec"]); diff != "" {
			t.Errorf("Service/ingestion-gateway-external-service spec mismatch (-want +got):\n%s", diff)
		}

		routeObj := findManifest(t, docs, "HTTPRoute", "metrics-ingest-route")
		wantRouteSpec := map[string]any{
			"parentRefs": []any{
				map[string]any{
					"name":        "xmc-gateway",
					"sectionName": "https",
				},
			},
			"hostnames": []any{"metrics-ingest.prod.example.com"},
			"rules": []any{
				map[string]any{
					"matches": []any{
						map[string]any{
							"path": map[string]any{
								"type":  "PathPrefix",
								"value": "/api/v1/metrics",
							},
						},
					},
					"backendRefs": []any{
						map[string]any{
							"name": "ingestion-gateway-external-service",
							"port": 8080,
						},
					},
				},
			},
		}
		if diff := cmp.Diff(wantRouteSpec, routeObj["spec"]); diff != "" {
			t.Errorf("HTTPRoute/metrics-ingest-route spec mismatch (-want +got):\n%s", diff)
		}

		hcObj := findManifest(t, docs, "HealthCheckPolicy", "ingestion-gateway-hc-policy")
		wantHCSpec := map[string]any{
			"default": map[string]any{
				"config": map[string]any{
					"type": "HTTP",
					"httpHealthCheck": map[string]any{
						"port":        8080,
						"requestPath": "/readyz",
					},
				},
			},
			"targetRef": map[string]any{
				"group": "",
				"kind":  "Service",
				"name":  "ingestion-gateway-external-service",
			},
		}
		if diff := cmp.Diff(wantHCSpec, hcObj["spec"]); diff != "" {
			t.Errorf("HealthCheckPolicy/ingestion-gateway-hc-policy spec mismatch (-want +got):\n%s", diff)
		}

		npObj := findManifest(t, docs, "NetworkPolicy", "ingestion-gateway-external-lb-network-policy")
		wantNPSpec := map[string]any{
			"podSelector": map[string]any{
				"matchLabels": map[string]any{
					"app":                         "ingestion-gateway",
					"xmc.google.com/metrics-auth": "true",
				},
			},
			"policyTypes": []any{"Ingress"},
			"ingress": []any{
				map[string]any{
					"from": []any{
						map[string]any{"ipBlock": map[string]any{"cidr": "130.211.0.0/22"}},
						map[string]any{"ipBlock": map[string]any{"cidr": "35.191.0.0/16"}},
					},
					"ports": []any{
						map[string]any{
							"protocol": "TCP",
							"port":     8080,
						},
					},
				},
			},
		}
		if diff := cmp.Diff(wantNPSpec, npObj["spec"]); diff != "" {
			t.Errorf("NetworkPolicy/ingestion-gateway-external-lb-network-policy spec mismatch (-want +got):\n%s", diff)
		}

		dep := rendered["ingestion-gateway/templates/deployment.yaml"]
		for _, want := range []string{
			`xmc.google.com/metrics-auth: "true"`,
			`"-require_auth=true"`,
			`secretName: "backend-oauth-secrets"`,
			`key: jwt-secret`,
			`path: jwt-secret`,
			`name: INGESTION_REQUIRE_AUTH`,
			`value: "/etc/auth-secrets/jwt-secret"`,
			`xmc.google.com/metrics-client-namespace: "true"`,
			`xmc.google.com/metrics-client: "true"`,
		} {
			if !strings.Contains(dep, want) {
				t.Errorf("deployment.yaml missing %q:\n%s", want, dep)
			}
		}
	})

	t.Run("requireAuth parsing table via shared helper agrees across deployment and httproute", func(t *testing.T) {
		cases := []struct {
			name      string
			set       bool
			val       any
			wantAllow bool
		}{
			{name: "bool true", set: true, val: true, wantAllow: true},
			{name: "string true", set: true, val: "true", wantAllow: true},
			{name: "string 1", set: true, val: "1", wantAllow: true},
			{name: "padded uppercase TRUE", set: true, val: " TRUE ", wantAllow: true},
			{name: "bool false", set: true, val: false, wantAllow: false},
			{name: "empty string", set: true, val: "", wantAllow: false},
			{name: "unset", set: false, wantAllow: false},
			{name: "string yes rejected", set: true, val: "yes", wantAllow: false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				igVals := map[string]any{
					"enabled":         true,
					"gatewayEnabled":  true,
					"gatewayHostname": "metrics-ingest.prod.example.com",
				}
				if tc.set {
					igVals["requireAuth"] = tc.val
				}
				rendered, err := render(map[string]any{"ingestionGatewayDeployment": igVals})
				if !tc.wantAllow {
					if err == nil || !strings.Contains(err.Error(), "requires requireAuth=true") {
						t.Fatalf("requireAuth=%v: expected fail-closed error, got err=%v", tc.val, err)
					}
					return
				}
				if err != nil {
					t.Fatalf("requireAuth=%v: unexpected render error: %v", tc.val, err)
				}
				route := rendered["ingestion-gateway/templates/httproute.yaml"]
				dep := rendered["ingestion-gateway/templates/deployment.yaml"]
				if !strings.Contains(route, "name: metrics-ingest-route") || !strings.Contains(route, "name: ingestion-gateway-external-service") {
					t.Errorf("requireAuth=%v: expected route and external service in httproute.yaml:\n%s", tc.val, route)
				}
				for _, want := range []string{`"-require_auth=true"`, `xmc.google.com/metrics-auth: "true"`, "name: INGESTION_REQUIRE_AUTH", "name: JWT_SECRET_FILE"} {
					if !strings.Contains(dep, want) {
						t.Errorf("requireAuth=%v: deployment.yaml missing %q:\n%s", tc.val, want, dep)
					}
				}
			})
		}
	})

	t.Run("gatewayLbProxyCidrs trims whitespace and rejects empty CIDR lists", func(t *testing.T) {
		rendered, err := render(map[string]any{
			"deployWorkload": true,
			"parameters": map[string]any{
				"gatewayEnabled":      "true",
				"requireAuth":         "true",
				"gatewayHostname":     "metrics-ingest.prod.example.com",
				"gatewayLbProxyCidrs": " 10.0.0.0/8 , 192.168.1.0/24 , ",
			},
		})
		if err != nil {
			t.Fatalf("render failed: %v", err)
		}
		route := rendered["ingestion-gateway/templates/httproute.yaml"]
		for _, want := range []string{`cidr: "10.0.0.0/8"`, `cidr: "192.168.1.0/24"`} {
			if !strings.Contains(route, want) {
				t.Errorf("httproute.yaml missing %q:\n%s", want, route)
			}
		}
		for _, bad := range []string{",", " , ", ""} {
			_, err := render(map[string]any{
				"deployWorkload": true,
				"parameters": map[string]any{
					"gatewayEnabled":      "true",
					"requireAuth":         "true",
					"gatewayHostname":     "metrics-ingest.prod.example.com",
					"gatewayLbProxyCidrs": bad,
				},
			})
			if err == nil || !strings.Contains(err.Error(), "gatewayLbProxyCidrs must contain at least one valid CIDR") {
				t.Errorf("gatewayLbProxyCidrs=%q: expected fail-closed CIDR error, got: %v", bad, err)
			}
		}
	})

	t.Run("bridge BuildHelmValues string parameters render CSI secret, auth pod, and external route", func(t *testing.T) {
		bridgeVals := BuildHelmValues(HelmComponentOptions{
			Ref:     ComponentRef{Namespace: "xmc", Name: "ingestion-gateway"},
			Profile: "stable-2026b",
			Enabled: true,
			Parameters: map[string]string{
				"requireAuth":       "true",
				"gatewayEnabled":    "true",
				"gatewayHostname":   "metrics-ingest.dev.example.com",
				"secretsCsiEnabled": "true",
				"gcpServiceAccount": "xmc-wl-sa@example.iam.gserviceaccount.com",
			},
		})
		rendered, err := render(bridgeVals)
		if err != nil {
			t.Fatalf("render(BuildHelmValues) failed: %v", err)
		}
		docs := parseRenderedManifests(t, rendered)
		saObj := findManifest(t, docs, "ServiceAccount", "ingestion-gateway-service-account")
		saMeta, _ := saObj["metadata"].(map[string]any)
		saAnn, _ := saMeta["annotations"].(map[string]any)
		if got := saAnn["iam.gke.io/gcp-service-account"]; got != "xmc-wl-sa@example.iam.gserviceaccount.com" {
			t.Errorf("ServiceAccount annotation = %v, want xmc-wl-sa@example.iam.gserviceaccount.com", got)
		}
		dep := rendered["ingestion-gateway/templates/deployment.yaml"]
		for _, want := range []string{
			`driver: secrets-store-gke.csi.k8s.io`,
			`secretProviderClass: "gcp-jwt-secret-provider"`,
			`serviceAccountName: "ingestion-gateway-service-account"`,
			`"-require_auth=true"`,
			`xmc.google.com/metrics-auth: "true"`,
			`name: INGESTION_REQUIRE_AUTH`,
			`value: "/etc/auth-secrets/jwt-secret"`,
		} {
			if !strings.Contains(dep, want) {
				t.Errorf("bridge-built deployment.yaml missing %q:\n%s", want, dep)
			}
		}
		if strings.Contains(dep, `secretName: "backend-jwt-secrets"`) {
			t.Errorf("bridge-built deployment.yaml should mount CSI volume directly rather than backend-jwt-secrets:\n%s", dep)
		}
		sa := rendered["ingestion-gateway/templates/serviceaccount.yaml"]
		for _, want := range []string{
			"kind: ServiceAccount",
			"name: ingestion-gateway-service-account",
			`iam.gke.io/gcp-service-account: "xmc-wl-sa@example.iam.gserviceaccount.com"`,
		} {
			if !strings.Contains(sa, want) {
				t.Errorf("bridge-built serviceaccount.yaml missing %q:\n%s", want, sa)
			}
		}
		route := rendered["ingestion-gateway/templates/httproute.yaml"]
		for _, want := range []string{
			"name: ingestion-gateway-external-service",
			"name: metrics-ingest-route",
			`"metrics-ingest.dev.example.com"`,
			"name: ingestion-gateway-hc-policy",
			"name: ingestion-gateway-external-lb-network-policy",
		} {
			if !strings.Contains(route, want) {
				t.Errorf("bridge-built httproute.yaml missing %q:\n%s", want, route)
			}
		}
	})

	t.Run("requireAuth with secretsCsiEnabled true mounts gcp-secrets-provider CSI volume", func(t *testing.T) {
		rendered, err := render(map[string]any{
			"ingestionGatewayDeployment": map[string]any{
				"enabled":           true,
				"requireAuth":       true,
				"secretsCsiEnabled": true,
				"gcpServiceAccount": "xmc-wl-sa@example.iam.gserviceaccount.com",
			},
		})
		if err != nil {
			t.Fatalf("render failed: %v", err)
		}
		dep := rendered["ingestion-gateway/templates/deployment.yaml"]
		if !strings.Contains(dep, `secretProviderClass: "gcp-jwt-secret-provider"`) || !strings.Contains(dep, `driver: secrets-store-gke.csi.k8s.io`) {
			t.Errorf("deployment.yaml expected gcp-jwt-secret-provider CSI volume with secretsCsiEnabled=true:\n%s", dep)
		}
		if !strings.Contains(dep, `serviceAccountName: "ingestion-gateway-service-account"`) {
			t.Errorf("deployment.yaml expected ingestion-gateway-service-account with secretsCsiEnabled=true:\n%s", dep)
		}
		if strings.Contains(dep, `secretName: "backend-jwt-secrets"`) {
			t.Errorf("deployment.yaml must not mount backend-jwt-secrets when CSI is enabled:\n%s", dep)
		}
	})

	t.Run("requireAuth with secretsCsiEnabled true and no service account fails closed", func(t *testing.T) {
		_, err := render(map[string]any{
			"ingestionGatewayDeployment": map[string]any{
				"enabled":           true,
				"requireAuth":       true,
				"secretsCsiEnabled": true,
			},
		})
		if err == nil {
			t.Fatal("expected fail-closed render error when secretsCsiEnabled=true without gcpServiceAccount, serviceAccountName, or jwtSecretName")
		}
	})

	t.Run("requireAuth with secretsCsiEnabled true and explicit serviceAccountName uses that SA", func(t *testing.T) {
		rendered, err := render(map[string]any{
			"ingestionGatewayDeployment": map[string]any{
				"enabled":            true,
				"requireAuth":        true,
				"secretsCsiEnabled":  true,
				"serviceAccountName": "xid-service",
			},
		})
		if err != nil {
			t.Fatalf("render failed: %v", err)
		}
		dep := rendered["ingestion-gateway/templates/deployment.yaml"]
		if !strings.Contains(dep, `serviceAccountName: "xid-service"`) || !strings.Contains(dep, `secretProviderClass: "gcp-jwt-secret-provider"`) {
			t.Errorf("deployment.yaml expected explicit serviceAccountName and CSI volume:\n%s", dep)
		}
	})

	t.Run("explicit jwtSecretName override wins over defaults", func(t *testing.T) {
		rendered, err := render(map[string]any{
			"ingestionGatewayDeployment": map[string]any{
				"enabled":       true,
				"requireAuth":   true,
				"jwtSecretName": "custom-jwt-secret",
			},
		})
		if err != nil {
			t.Fatalf("render failed: %v", err)
		}
		if dep := rendered["ingestion-gateway/templates/deployment.yaml"]; !strings.Contains(dep, `secretName: "custom-jwt-secret"`) {
			t.Errorf("deployment.yaml expected custom-jwt-secret:\n%s", dep)
		}
	})
}

func parseRenderedManifests(t *testing.T, rendered map[string]string) []map[string]any {
	t.Helper()
	var docs []map[string]any
	for path, raw := range rendered {
		dec := yaml.NewDecoder(strings.NewReader(raw))
		for {
			var doc map[string]any
			err := dec.Decode(&doc)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("failed to parse YAML in %s: %v\n%s", path, err, raw)
			}
			if len(doc) == 0 {
				continue
			}
			if apiVersion, _ := doc["apiVersion"].(string); apiVersion == "" {
				t.Fatalf("document in %s missing apiVersion: %+v\n%s", path, doc, raw)
			}
			if kind, _ := doc["kind"].(string); kind == "" {
				t.Fatalf("document in %s missing kind: %+v\n%s", path, doc, raw)
			}
			docs = append(docs, doc)
		}
	}
	return docs
}

func findManifest(t *testing.T, docs []map[string]any, kind, name string) map[string]any {
	t.Helper()
	for _, doc := range docs {
		k, _ := doc["kind"].(string)
		meta, _ := doc["metadata"].(map[string]any)
		n, _ := meta["name"].(string)
		if k == kind && n == name {
			return doc
		}
	}
	t.Fatalf("manifest %s/%s not found in rendered documents", kind, name)
	return nil
}

func TestLoadEmbeddedChart(t *testing.T) {
	tests := []struct {
		name      string
		fsys      fs.FS
		wantChart string
		wantErr   bool
	}{
		{name: "nil filesystem", fsys: nil},
		{name: "missing root", fsys: fstest.MapFS{}},
		{
			name: "chart with templates",
			fsys: fstest.MapFS{
				"components/demo/Chart.yaml":            {Data: []byte("apiVersion: v2\nname: demo\nversion: 1.0.0\n")},
				"components/demo/templates/config.yaml": {Data: []byte("kind: ConfigMap\n")},
			},
			wantChart: "demo",
		},
		{
			name:    "malformed Chart.yaml",
			fsys:    fstest.MapFS{"components/demo/Chart.yaml": {Data: []byte("name: [unterminated\n")}},
			wantErr: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ch, err := loadEmbeddedChart(tc.fsys, "components/demo")
			if (err != nil) != tc.wantErr {
				t.Fatalf("loadEmbeddedChart() error = %v, wantErr %v", err, tc.wantErr)
			}
			got := ""
			if ch != nil {
				got = ch.Name()
			}
			if got != tc.wantChart {
				t.Errorf("loadEmbeddedChart() chart = %q, want %q", got, tc.wantChart)
			}
		})
	}
}

func TestComponentChartDigest(t *testing.T) {
	baseFS := func(tpl string) fstest.MapFS {
		return fstest.MapFS{
			"components/hpo/Chart.yaml":            {Data: []byte("apiVersion: v2\nname: hpo\nversion: 0.1.0\n")},
			"components/hpo/values.yaml":           {Data: []byte("replicaCount: 1\n")},
			"components/hpo/templates/deploy.yaml": {Data: []byte(tpl)},
		}
	}
	chartsA := ProfileCharts{DefaultProfile: baseFS("args: [-a]\n"), "stable-metadata-only": fstest.MapFS{}}
	chartsB := ProfileCharts{DefaultProfile: baseFS("args: [-b]\n")}

	d1, err := chartsA.componentChartDigest(DefaultProfile, "hpo")
	if err != nil || !strings.HasPrefix(d1, "sha256:") {
		t.Fatalf("componentChartDigest() = (%q, %v), want sha256:... and nil err", d1, err)
	}
	d2, err := chartsA.componentChartDigest(DefaultProfile, "hpo")
	if err != nil || d2 != d1 {
		t.Fatalf("componentChartDigest() repeat = (%q, %v), want %q", d2, err, d1)
	}
	dFallback, err := chartsA.componentChartDigest("stable-metadata-only", "hpo")
	if err != nil || dFallback != d1 {
		t.Errorf("metadata-only fallback digest = (%q, %v), want %q", dFallback, err, d1)
	}
	dChanged, err := chartsB.componentChartDigest(DefaultProfile, "hpo")
	if err != nil || dChanged == d1 {
		t.Errorf("changed template digest = (%q, %v), want different from %q", dChanged, err, d1)
	}
	if dMissing, err := chartsA.componentChartDigest(DefaultProfile, "unknown"); err != nil || dMissing != "" {
		t.Errorf("missing component digest = (%q, %v), want (\"\", nil)", dMissing, err)
	}
	if dUnsafe, err := chartsA.componentChartDigest(DefaultProfile, "../hpo"); err != nil || dUnsafe != "" {
		t.Errorf("unsafe component digest = (%q, %v), want (\"\", nil)", dUnsafe, err)
	}

	// Verify digestChartFiles is independent of input slice order.
	f1 := &loader.BufferedFile{Name: "Chart.yaml", Data: []byte("name: hpo\n")}
	f2 := &loader.BufferedFile{Name: "templates/deploy.yaml", Data: []byte("kind: Deployment\n")}
	if got1, got2 := digestChartFiles([]*loader.BufferedFile{f1, f2}), digestChartFiles([]*loader.BufferedFile{f2, f1}); got1 != got2 {
		t.Errorf("digestChartFiles order sensitivity: %q != %q", got1, got2)
	}
}
