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
// finally DefaultIAPIssuer. Leading and trailing whitespace is trimmed from both inputs. Services
// that derive a JWKS URL from OIDC_ISSUER_URL use this so the expected issuer matches that OIDC
// provider when IAP_EXPECTED_ISSUER is unset.
func ResolveIAPIssuer(configured, oidcIssuer string) string {
	if configured = strings.TrimSpace(configured); configured != "" {
		return configured
	}
	if oidcIssuer = strings.TrimSpace(oidcIssuer); oidcIssuer != "" {
		return oidcIssuer
	}
	return DefaultIAPIssuer
}

// LoadIAPIssuer loads the expected token issuer from EnvIAPExpectedIssuer. When unset, empty, or
// whitespace-only, it logs a warning and returns DefaultIAPIssuer.
func LoadIAPIssuer(ctx context.Context) string {
	if issuer := strings.TrimSpace(os.Getenv(EnvIAPExpectedIssuer)); issuer != "" {
		return issuer
	}
	logging.Warn(ctx, EnvIAPExpectedIssuer+" environment variable is not set or empty, using default issuer")
	return DefaultIAPIssuer
}

// LoadIAPIssuerWithOIDCFallback loads the expected token issuer from EnvIAPExpectedIssuer,
// falling back to EnvOIDCIssuerURL and finally DefaultIAPIssuer. When both environment variables
// are unset, empty, or whitespace-only, it logs a warning before returning DefaultIAPIssuer.
func LoadIAPIssuerWithOIDCFallback(ctx context.Context) string {
	iapEnv := strings.TrimSpace(os.Getenv(EnvIAPExpectedIssuer))
	oidcEnv := strings.TrimSpace(os.Getenv(EnvOIDCIssuerURL))
	if iapEnv == "" && oidcEnv == "" {
		logging.Warn(ctx, EnvIAPExpectedIssuer+" and "+EnvOIDCIssuerURL+" are not set or empty, using default issuer")
	}
	return ResolveIAPIssuer(iapEnv, oidcEnv)
}

// ResolveConfiguredIssuer returns explicit when non-empty, otherwise EnvIAPExpectedIssuer,
// otherwise EnvOIDCIssuerURL, or "" when none are configured (trimming surrounding whitespace).
// Callers that derive a JWKS URL from the returned issuer use this so an unconfigured deployment
// stays empty instead of fabricating a JWKS URL from DefaultIAPIssuer.
func ResolveConfiguredIssuer(explicit string) string {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return trimmed
	}
	if issuer := strings.TrimSpace(os.Getenv(EnvIAPExpectedIssuer)); issuer != "" {
		return issuer
	}
	return strings.TrimSpace(os.Getenv(EnvOIDCIssuerURL))
}
