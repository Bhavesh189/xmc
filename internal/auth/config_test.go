// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package auth

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"xmanager_cloud/internal/logging"
)

func TestResolveIAPIssuer(t *testing.T) {
	tests := []struct {
		name, configured, oidcIssuer, want string
	}{
		{name: "both empty defaults to IAP", want: DefaultIAPIssuer},
		{name: "whitespace-only defaults to IAP", configured: "   ", oidcIssuer: " \t\n ", want: DefaultIAPIssuer},
		{name: "falls back to trimmed OIDC issuer", oidcIssuer: " https://dex.example.com/dex ", want: "https://dex.example.com/dex"},
		{name: "configured overrides OIDC issuer", configured: " https://iap.example.com\n", oidcIssuer: "https://dex.example.com/dex", want: "https://iap.example.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ResolveIAPIssuer(tt.configured, tt.oidcIssuer); got != tt.want {
				t.Errorf("ResolveIAPIssuer(%q, %q) = %q, want %q", tt.configured, tt.oidcIssuer, got, tt.want)
			}
		})
	}
}

func TestResolveConfiguredIssuer(t *testing.T) {
	tests := []struct {
		name, explicit, iapEnv, oidcEnv, want string
	}{
		{name: "all empty returns empty string", want: ""},
		{name: "all whitespace returns empty string", explicit: "  ", iapEnv: "\t", oidcEnv: "\n", want: ""},
		{name: "falls back to trimmed OIDC_ISSUER_URL", oidcEnv: " https://oidc.example.com/dex ", want: "https://oidc.example.com/dex"},
		{name: "IAP_EXPECTED_ISSUER overrides OIDC_ISSUER_URL", iapEnv: "https://iap.example.com", oidcEnv: "https://oidc.example.com/dex", want: "https://iap.example.com"},
		{name: "explicit issuer overrides env vars", explicit: "https://explicit.example.com/dex", iapEnv: "https://iap.example.com", oidcEnv: "https://oidc.example.com/dex", want: "https://explicit.example.com/dex"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(EnvIAPExpectedIssuer, tt.iapEnv)
			t.Setenv(EnvOIDCIssuerURL, tt.oidcEnv)
			if got := ResolveConfiguredIssuer(tt.explicit); got != tt.want {
				t.Errorf("ResolveConfiguredIssuer(%q) = %q, want %q", tt.explicit, got, tt.want)
			}
		})
	}
}

func TestLoadIAPIssuer(t *testing.T) {
	tests := []struct {
		name, iapEnv, oidcEnv, want string
		wantWarn                    bool
	}{
		{name: "both unset warns and returns default", want: DefaultIAPIssuer, wantWarn: true},
		{name: "both whitespace warns and returns default", iapEnv: "  ", oidcEnv: "\t\n", want: DefaultIAPIssuer, wantWarn: true},
		{name: "falls back to trimmed OIDC_ISSUER_URL without warning", oidcEnv: " https://oidc.example.com/dex\n", want: "https://oidc.example.com/dex"},
		{name: "IAP_EXPECTED_ISSUER overrides OIDC_ISSUER_URL without warning", iapEnv: " https://iap.example.com ", oidcEnv: "https://oidc.example.com/dex", want: "https://iap.example.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(EnvIAPExpectedIssuer, tt.iapEnv)
			t.Setenv(EnvOIDCIssuerURL, tt.oidcEnv)

			var buf bytes.Buffer
			ctx := logging.WithLogger(t.Context(), slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))

			if got := LoadIAPIssuer(ctx); got != tt.want {
				t.Errorf("LoadIAPIssuer() = %q, want %q", got, tt.want)
			}
			if gotWarn := strings.Contains(buf.String(), "level=WARN"); gotWarn != tt.wantWarn {
				t.Errorf("LoadIAPIssuer() logged warning = %v (logs: %q), want %v", gotWarn, buf.String(), tt.wantWarn)
			}
		})
	}
}
