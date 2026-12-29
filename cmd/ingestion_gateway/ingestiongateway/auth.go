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

package ingestiongateway

import (
	"net/http"
	"strings"

	"xmanager_cloud/pkg/auth/oauth2"
)

// AuthMiddleware enforces Bearer JWT authentication on metrics ingestion endpoints.
// Only CLI-audience session tokens (oauth2.CLIAudience) are accepted so browser
// Dashboard session cookies (oauth2.FrontendAudience) cannot be replayed here.
type AuthMiddleware struct {
	requireAuth bool
	jwtSecret   []byte
	metrics     *GatewayMetrics
}

// NewAuthMiddleware constructs an AuthMiddleware using the given requirement flag,
// HS256 signing secret, and optional Prometheus metrics recorder.
func NewAuthMiddleware(requireAuth bool, jwtSecret string, metrics *GatewayMetrics) *AuthMiddleware {
	return &AuthMiddleware{
		requireAuth: requireAuth,
		jwtSecret:   []byte(jwtSecret),
		metrics:     metrics,
	}
}

// Middleware wraps next with Bearer token verification whenever authentication is
// required or a JWT signing secret is configured.
func (am *AuthMiddleware) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !am.requireAuth && len(am.jwtSecret) == 0 {
			next.ServeHTTP(w, r)
			return
		}

		authHeader := r.Header.Get("Authorization")
		tokenStr, ok := strings.CutPrefix(authHeader, "Bearer ")
		if !ok || strings.TrimSpace(tokenStr) == "" {
			if am.metrics != nil {
				am.metrics.RecordAuthFailure("missing_token")
			}
			http.Error(w, "Unauthorized: missing or invalid Authorization header", http.StatusUnauthorized)
			return
		}

		if am.validateToken(tokenStr) {
			next.ServeHTTP(w, r)
			return
		}

		if am.metrics != nil {
			am.metrics.RecordAuthFailure("invalid_token")
		}
		http.Error(w, "Unauthorized: invalid token", http.StatusUnauthorized)
	})
}

func (am *AuthMiddleware) validateToken(tokenStr string) bool {
	if len(am.jwtSecret) == 0 {
		return false
	}
	_, err := oauth2.ParseSessionToken(tokenStr, am.jwtSecret, oauth2.CLIAudience)
	return err == nil
}
