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
	"context"
	"os"
	"strings"

	"xmanager_cloud/internal/logging"
	"xmanager_cloud/pkg/auth/oauth2"
)

// Environment variable names for shared deployment token issuer configuration.
const (
	// EnvIAPExpectedIssuer is the environment variable name for the expected IAP/OIDC token issuer.
	EnvIAPExpectedIssuer = "IAP_EXPECTED_ISSUER"
	// EnvOIDCIssuerURL is the environment variable name for the OIDC issuer URL fallback.
	EnvOIDCIssuerURL = oauth2.EnvOIDCIssuerURL
)

// DefaultIAPIssuer is the default IAP issuer.
const DefaultIAPIssuer = "https://cloud.google.com/iap"

// ResolveIAPIssuer returns configured when non-empty, otherwise oidcIssuer when non-empty, and
// finally DefaultIAPIssuer, trimming surrounding whitespace.
func ResolveIAPIssuer(configured, oidcIssuer string) string {
	if configured = strings.TrimSpace(configured); configured != "" {
		return configured
	}
	if oidcIssuer = strings.TrimSpace(oidcIssuer); oidcIssuer != "" {
		return oidcIssuer
	}
	return DefaultIAPIssuer
}

// ResolveConfiguredIssuer returns the first non-empty trimmed value among explicit,
// EnvIAPExpectedIssuer, and EnvOIDCIssuerURL, or "" when none are configured.
func ResolveConfiguredIssuer(explicit string) string {
	for _, candidate := range []string{explicit, os.Getenv(EnvIAPExpectedIssuer), os.Getenv(EnvOIDCIssuerURL)} {
		if v := strings.TrimSpace(candidate); v != "" {
			return v
		}
	}
	return ""
}

// LoadIAPIssuer loads the deployment's expected token issuer from EnvIAPExpectedIssuer, falling
// back to EnvOIDCIssuerURL and finally DefaultIAPIssuer (logging a warning when both are unset).
func LoadIAPIssuer(ctx context.Context) string {
	if issuer := ResolveConfiguredIssuer(""); issuer != "" {
		return issuer
	}
	logging.Warn(ctx, EnvIAPExpectedIssuer+" and "+EnvOIDCIssuerURL+" are not set or empty, using default issuer")
	return DefaultIAPIssuer
}
