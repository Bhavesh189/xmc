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
		name       string
		configured string
		oidcIssuer string
		want       string
	}{
		{name: "both empty defaults to IAP", want: DefaultIAPIssuer},
		{name: "falls back to OIDC issuer", oidcIssuer: "https://dex.example.com/dex", want: "https://dex.example.com/dex"},
		{name: "uses configured issuer", configured: "https://iap.example.com", want: "https://iap.example.com"},
		{name: "configured overrides OIDC issuer", configured: "https://iap.example.com", oidcIssuer: "https://dex.example.com/dex", want: "https://iap.example.com"},
		{name: "whitespace-only values default to IAP", configured: "   ", oidcIssuer: " \t\n ", want: DefaultIAPIssuer},
		{name: "trims surrounding whitespace on resolved issuer", configured: "  https://iap.example.com \n", want: "https://iap.example.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ResolveIAPIssuer(tt.configured, tt.oidcIssuer); got != tt.want {
				t.Errorf("ResolveIAPIssuer(%q, %q) = %q, want %q", tt.configured, tt.oidcIssuer, got, tt.want)
			}
		})
	}
}

func TestLoadIAPIssuer(t *testing.T) {
	tests := []struct {
		name     string
		iapEnv   string
		oidcEnv  string
		want     string
		wantWarn bool
	}{
		{
			name:     "unset warns and returns default issuer",
			want:     DefaultIAPIssuer,
			wantWarn: true,
		},
		{
			name:     "whitespace warns and returns default issuer",
			iapEnv:   "  \t\n ",
			want:     DefaultIAPIssuer,
			wantWarn: true,
		},
		{
			name:     "ignores OIDC_ISSUER_URL when IAP_EXPECTED_ISSUER is unset",
			oidcEnv:  "https://oidc.example.com/dex",
			want:     DefaultIAPIssuer,
			wantWarn: true,
		},
		{
			name:     "uses trimmed IAP_EXPECTED_ISSUER without warning",
			iapEnv:   "  https://iap.example.com  ",
			oidcEnv:  "https://oidc.example.com/dex",
			want:     "https://iap.example.com",
			wantWarn: false,
		},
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
			gotWarn := strings.Contains(buf.String(), "level=WARN")
			if gotWarn != tt.wantWarn {
				t.Errorf("LoadIAPIssuer() logged warning = %v (logs: %q), want %v", gotWarn, buf.String(), tt.wantWarn)
			}
		})
	}
}

func TestLoadIAPIssuerWithOIDCFallback(t *testing.T) {
	tests := []struct {
		name     string
		iapEnv   string
		oidcEnv  string
		want     string
		wantWarn bool
	}{
		{
			name:     "both unset warns and returns default issuer",
			want:     DefaultIAPIssuer,
			wantWarn: true,
		},
		{
			name:     "both whitespace warns and returns default issuer",
			iapEnv:   "   ",
			oidcEnv:  " \t\n ",
			want:     DefaultIAPIssuer,
			wantWarn: true,
		},
		{
			name:     "falls back to trimmed OIDC_ISSUER_URL without warning",
			iapEnv:   "   ",
			oidcEnv:  "  https://oidc.example.com/dex\n",
			want:     "https://oidc.example.com/dex",
			wantWarn: false,
		},
		{
			name:     "IAP_EXPECTED_ISSUER overrides OIDC_ISSUER_URL without warning",
			iapEnv:   "https://iap.example.com",
			oidcEnv:  "https://oidc.example.com/dex",
			want:     "https://iap.example.com",
			wantWarn: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(EnvIAPExpectedIssuer, tt.iapEnv)
			t.Setenv(EnvOIDCIssuerURL, tt.oidcEnv)

			var buf bytes.Buffer
			ctx := logging.WithLogger(t.Context(), slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))

			if got := LoadIAPIssuerWithOIDCFallback(ctx); got != tt.want {
				t.Errorf("LoadIAPIssuerWithOIDCFallback() = %q, want %q", got, tt.want)
			}
			gotWarn := strings.Contains(buf.String(), "level=WARN")
			if gotWarn != tt.wantWarn {
				t.Errorf("LoadIAPIssuerWithOIDCFallback() logged warning = %v (logs: %q), want %v", gotWarn, buf.String(), tt.wantWarn)
			}
		})
	}
}

func TestResolveConfiguredIssuer(t *testing.T) {
	tests := []struct {
		name     string
		explicit string
		iapEnv   string
		oidcEnv  string
		want     string
	}{
		{
			name: "all empty returns empty string without IAP default",
			want: "",
		},
		{
			name:     "all whitespace returns empty string",
			explicit: "   ",
			iapEnv:   " \t ",
			oidcEnv:  " \n ",
			want:     "",
		},
		{
			name:    "falls back to trimmed OIDC_ISSUER_URL",
			oidcEnv: "  https://oidc.example.com/dex  ",
			want:    "https://oidc.example.com/dex",
		},
		{
			name:    "IAP_EXPECTED_ISSUER overrides OIDC_ISSUER_URL",
			iapEnv:  "https://iap.example.com",
			oidcEnv: "https://oidc.example.com/dex",
			want:    "https://iap.example.com",
		},
		{
			name:     "explicit issuer overrides env vars",
			explicit: "https://explicit.example.com/dex",
			iapEnv:   "https://iap.example.com",
			oidcEnv:  "https://oidc.example.com/dex",
			want:     "https://explicit.example.com/dex",
		},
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
