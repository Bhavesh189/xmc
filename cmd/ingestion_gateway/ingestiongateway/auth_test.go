// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package ingestiongateway

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"xmanager_cloud/pkg/auth/oauth2"
)

func TestAuthMiddleware(t *testing.T) {
	jwtSecret := "my-secret-that-must-be-long-enough-for-hs256"
	otherSecret := "a-different-secret-that-is-also-32-bytes-long"

	validCLIToken, err := oauth2.GenerateCLISessionToken("user@example.com", "Test User", "jti-1", time.Hour, []byte(jwtSecret))
	if err != nil {
		t.Fatalf("GenerateCLISessionToken() failed: %v", err)
	}
	expiredCLIToken, err := oauth2.GenerateCLISessionToken("user@example.com", "Test User", "jti-2", -time.Minute, []byte(jwtSecret))
	if err != nil {
		t.Fatalf("GenerateCLISessionToken(expired) failed: %v", err)
	}
	wrongSecretToken, err := oauth2.GenerateCLISessionToken("user@example.com", "Test User", "jti-3", time.Hour, []byte(otherSecret))
	if err != nil {
		t.Fatalf("GenerateCLISessionToken(wrong secret) failed: %v", err)
	}
	frontendToken, err := oauth2.GenerateSessionToken("user@example.com", "Test User", "", time.Hour, []byte(jwtSecret))
	if err != nil {
		t.Fatalf("GenerateSessionToken() failed: %v", err)
	}

	tests := []struct {
		name              string
		reqAuth           bool
		secret            string
		authHeader        string
		wantCode          int
		wantFailureReason string
	}{
		{
			name:     "disabled passthrough",
			reqAuth:  false,
			secret:   "",
			wantCode: http.StatusOK,
		},
		{
			name:              "missing Authorization header",
			reqAuth:           true,
			secret:            jwtSecret,
			wantCode:          http.StatusUnauthorized,
			wantFailureReason: "missing_token",
		},
		{
			name:              "non-Bearer Authorization header",
			reqAuth:           true,
			secret:            jwtSecret,
			authHeader:        "Basic dXNlcjpwYXNz",
			wantCode:          http.StatusUnauthorized,
			wantFailureReason: "missing_token",
		},
		{
			name:              "empty Bearer token",
			reqAuth:           true,
			secret:            jwtSecret,
			authHeader:        "Bearer   ",
			wantCode:          http.StatusUnauthorized,
			wantFailureReason: "missing_token",
		},
		{
			name:       "valid CLI JWT",
			reqAuth:    true,
			secret:     jwtSecret,
			authHeader: "Bearer " + validCLIToken,
			wantCode:   http.StatusOK,
		},
		{
			name:       "secret configured enforces auth even when requireAuth false",
			reqAuth:    false,
			secret:     jwtSecret,
			authHeader: "Bearer " + validCLIToken,
			wantCode:   http.StatusOK,
		},
		{
			name:              "secret configured rejects missing header even when requireAuth false",
			reqAuth:           false,
			secret:            jwtSecret,
			wantCode:          http.StatusUnauthorized,
			wantFailureReason: "missing_token",
		},
		{
			name:              "dashboard FrontendAudience token rejected",
			reqAuth:           true,
			secret:            jwtSecret,
			authHeader:        "Bearer " + frontendToken,
			wantCode:          http.StatusUnauthorized,
			wantFailureReason: "invalid_token",
		},
		{
			name:              "expired CLI JWT rejected",
			reqAuth:           true,
			secret:            jwtSecret,
			authHeader:        "Bearer " + expiredCLIToken,
			wantCode:          http.StatusUnauthorized,
			wantFailureReason: "invalid_token",
		},
		{
			name:              "wrong signing secret rejected",
			reqAuth:           true,
			secret:            jwtSecret,
			authHeader:        "Bearer " + wrongSecretToken,
			wantCode:          http.StatusUnauthorized,
			wantFailureReason: "invalid_token",
		},
		{
			name:              "malformed token rejected",
			reqAuth:           true,
			secret:            jwtSecret,
			authHeader:        "Bearer bogus",
			wantCode:          http.StatusUnauthorized,
			wantFailureReason: "invalid_token",
		},
		{
			name:              "requireAuth true with empty secret fails closed",
			reqAuth:           true,
			secret:            "",
			authHeader:        "Bearer " + validCLIToken,
			wantCode:          http.StatusUnauthorized,
			wantFailureReason: "invalid_token",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			metrics := NewGatewayMetrics(prometheus.NewRegistry())
			am := NewAuthMiddleware(tc.reqAuth, tc.secret, metrics)

			req := httptest.NewRequest(http.MethodPost, "/api/v1/metrics", nil)
			if tc.authHeader != "" {
				req.Header.Set("Authorization", tc.authHeader)
			}

			rr := httptest.NewRecorder()
			handler := am.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))

			handler.ServeHTTP(rr, req)

			if rr.Code != tc.wantCode {
				t.Errorf("status = %d, want %d", rr.Code, tc.wantCode)
			}

			wantMissing := 0.0
			wantInvalid := 0.0
			if tc.wantFailureReason == "missing_token" {
				wantMissing = 1.0
			} else if tc.wantFailureReason == "invalid_token" {
				wantInvalid = 1.0
			}

			if got := testutil.ToFloat64(metrics.AuthFailuresTotal.WithLabelValues("missing_token")); got != wantMissing {
				t.Errorf("AuthFailuresTotal[missing_token] = %v, want %v", got, wantMissing)
			}
			if got := testutil.ToFloat64(metrics.AuthFailuresTotal.WithLabelValues("invalid_token")); got != wantInvalid {
				t.Errorf("AuthFailuresTotal[invalid_token] = %v, want %v", got, wantInvalid)
			}
		})
	}
}
