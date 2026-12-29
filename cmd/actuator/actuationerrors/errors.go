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

// Package actuationerrors centralizes retryability classification and skip error types shared by
// the actuator Kubernetes client and task handler.
package actuationerrors

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/api/googleapi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"xmanager_cloud/internal/grpcerr"
)

// ErrCreateSkipped signals that a CREATE actuation task was intentionally skipped because the
// stored work unit is no longer eligible (stopped, terminal, superseded execution, or missing).
// Callers close the operation with the error and acknowledge the task without retrying or DLQ.
var ErrCreateSkipped = errors.New("create work unit skipped")

type createSkippedError struct {
	code   codes.Code
	reason string
}

// NewCreateSkippedError constructs an error matching ErrCreateSkipped with a gRPC status code and
// human-readable reason for recording on the work unit operation.
func NewCreateSkippedError(code codes.Code, reason string) error {
	return &createSkippedError{code: code, reason: reason}
}

func (e *createSkippedError) Error() string {
	return e.reason
}

func (e *createSkippedError) Unwrap() []error {
	switch e.code {
	case codes.NotFound:
		return []error{ErrCreateSkipped, grpcerr.ErrNotFound}
	case codes.FailedPrecondition:
		return []error{ErrCreateSkipped, grpcerr.ErrFailedPrecondition}
	default:
		return []error{ErrCreateSkipped}
	}
}

func (e *createSkippedError) GRPCStatus() *status.Status {
	return status.New(e.code, e.reason)
}

type retryableError struct {
	err error
}

// MarkRetryable wraps err so IsRetryable reports it as retryable regardless of underlying type.
func MarkRetryable(err error) error {
	if err == nil {
		return nil
	}
	return &retryableError{err: err}
}

func (e *retryableError) Error() string {
	return e.err.Error()
}

func (e *retryableError) Unwrap() error {
	return e.err
}

// IsRetryable is the single retryability classifier for actuator operations and Redis tasks.
func IsRetryable(err error) bool {
	if err == nil || errors.Is(err, ErrCreateSkipped) {
		return false
	}
	var marked *retryableError
	if errors.As(err, &marked) && marked != nil {
		return true
	}
	return isTimeoutOrNetworkError(err) ||
		isHTTPRetryableError(err) ||
		isK8sRetryableError(err) ||
		isGRPCRetryableError(err) ||
		isPostgresRetryableError(err)
}

func isTimeoutOrNetworkError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	var timeoutErr interface{ Timeout() bool }
	if errors.As(err, &timeoutErr) && timeoutErr != nil && timeoutErr.Timeout() {
		return true
	}
	var tempErr interface{ Temporary() bool }
	return errors.As(err, &tempErr) && tempErr != nil && tempErr.Temporary()
}

func isTransientHTTPStatus(code int) bool {
	switch code {
	case http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func isHTTPRetryableError(err error) bool {
	var gErr *googleapi.Error
	if errors.As(err, &gErr) && gErr != nil && isTransientHTTPStatus(gErr.Code) {
		return true
	}
	var statusCodeErr interface{ StatusCode() int }
	if errors.As(err, &statusCodeErr) && statusCodeErr != nil && isTransientHTTPStatus(statusCodeErr.StatusCode()) {
		return true
	}
	var httpStatusErr interface{ HTTPStatusCode() int }
	return errors.As(err, &httpStatusErr) && httpStatusErr != nil && isTransientHTTPStatus(httpStatusErr.HTTPStatusCode())
}

func isK8sRetryableError(err error) bool {
	var statusErr *apierrors.StatusError
	if errors.As(err, &statusErr) {
		if statusErr == nil {
			return false
		}
		err = statusErr
	}
	return apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err) ||
		apierrors.IsTooManyRequests(err) || apierrors.IsServiceUnavailable(err) ||
		apierrors.IsInternalError(err) || apierrors.IsConflict(err)
}

func isGRPCRetryableError(err error) bool {
	var grpcStatus interface{ GRPCStatus() *status.Status }
	if !errors.As(err, &grpcStatus) || grpcStatus == nil {
		return false
	}
	st := grpcStatus.GRPCStatus()
	if st == nil {
		return false
	}
	switch st.Code() {
	case codes.Unavailable, codes.DeadlineExceeded, codes.Aborted, codes.ResourceExhausted:
		return true
	default:
		return false
	}
}

// PostgreSQL SQLSTATE codes and class prefixes that represent transient, retryable failures.
// See https://www.postgresql.org/docs/current/errcodes-appendix.html.
const (
	// Class 08: Connection Exception (e.g., connection_failure, sqlclient_unable_to_establish_sqlconnection).
	pgSQLStateClassConnectionException = "08"
	// Class 53: Insufficient Resources (e.g., too_many_connections, out_of_memory).
	pgSQLStateClassInsufficientResources = "53"
	// 40001: serialization_failure (concurrent transaction conflict).
	pgSQLStateSerializationFailure = "40001"
	// 40P01: deadlock_detected.
	pgSQLStateDeadlockDetected = "40P01"
	// 57P01: admin_shutdown (server shutting down / restarting).
	pgSQLStateAdminShutdown = "57P01"
	// 57P02: crash_shutdown (server crash recovery).
	pgSQLStateCrashShutdown = "57P02"
	// 57P03: cannot_connect_now (server starting up).
	pgSQLStateCannotConnectNow = "57P03"
)

func isPostgresRetryableError(err error) bool {
	var connectErr *pgconn.ConnectError
	if errors.As(err, &connectErr) && connectErr != nil {
		return true
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr == nil {
		return false
	}
	switch pgErr.Code {
	case pgSQLStateSerializationFailure,
		pgSQLStateDeadlockDetected,
		pgSQLStateAdminShutdown,
		pgSQLStateCrashShutdown,
		pgSQLStateCannotConnectNow:
		return true
	}
	return strings.HasPrefix(pgErr.Code, pgSQLStateClassConnectionException) ||
		strings.HasPrefix(pgErr.Code, pgSQLStateClassInsufficientResources)
}
