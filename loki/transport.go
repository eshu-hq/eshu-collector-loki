// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/eshu-hq/eshu-sdk/collector/transport"

	"gopkg.in/yaml.v3"
)

type apiResponse[T any] struct {
	Status    string `json:"status"`
	Data      T      `json:"data"`
	ErrorType string `json:"errorType"`
	Error     string `json:"error"`
}

func (r *apiResponse[T]) apiStatus() (string, string) {
	if r == nil {
		return "", ""
	}
	return strings.TrimSpace(r.Status), strings.TrimSpace(r.ErrorType)
}

// ProviderAPIError carries a bounded Loki API status failure. Operation
// names the bounded endpoint token for the call that failed; it is set by
// the client from the endpoint vocabulary and never carries a URL, query
// string, or provider ID.
type ProviderAPIError struct {
	Status    string
	ErrorType string
	Operation string
}

// FailureOperation returns the bounded endpoint token for the failed call,
// or "" when the failure carries none.
func (e ProviderAPIError) FailureOperation() string {
	return e.Operation
}

func (e ProviderAPIError) Error() string {
	status := strings.TrimSpace(e.Status)
	if status == "" {
		status = "error"
	}
	errorType := strings.TrimSpace(e.ErrorType)
	if errorType == "" {
		return fmt.Sprintf("loki provider returned API status %q", status)
	}
	return fmt.Sprintf("loki provider returned API status %q: %s", status, errorType)
}

type apiStatusReader interface {
	apiStatus() (string, string)
}

func (c HTTPClient) doJSON(
	ctx context.Context,
	target TargetConfig,
	endpoint string,
	query url.Values,
	out any,
	result *CollectionResult,
	resourceClass string,
) (bool, error) {
	ok, err := c.do(ctx, target, endpoint, query, out, nil, result, resourceClass)
	if err != nil || !ok {
		return ok, err
	}
	if statusReader, ok := out.(apiStatusReader); ok {
		status, errorType := statusReader.apiStatus()
		if status != "" && status != "success" {
			return false, ProviderAPIError{Status: status, ErrorType: errorType, Operation: lokiOperationForEndpoint(endpoint)}
		}
	}
	return true, nil
}

// isAllowedMetadataEndpoint enforces the structural metadata-only invariant:
// this collector must never query raw log lines via /query, /query_range, or
// /tail. Any non-metadata endpoint fails closed before any network call.
func isAllowedMetadataEndpoint(endpoint string) bool {
	return lokiOperationForEndpoint(endpoint) != ""
}

// lokiOperationForEndpoint maps a Loki API endpoint to its bounded failure
// operation token (#8258). Only metadata endpoints are admitted; raw log query
// endpoints return "" and fail closed.
func lokiOperationForEndpoint(endpoint string) string {
	switch endpoint {
	case labelsEndpoint:
		return "list_labels"
	case seriesEndpoint:
		return "list_series"
	case rulesEndpoint:
		return "list_rules"
	case alertsEndpoint:
		return "list_active_alerts"
	case volumeEndpoint:
		return "index_volume"
	default:
		const prefix = "/loki/api/v1/label/"
		const suffix = "/values"
		if strings.HasPrefix(endpoint, prefix) && strings.HasSuffix(endpoint, suffix) && len(endpoint) > len(prefix)+len(suffix) {
			segment := endpoint[len(prefix) : len(endpoint)-len(suffix)]
			if isValidLabelPathSegment(segment) {
				return "list_label_values"
			}
		}
		return ""
	}
}

func isValidLabelPathSegment(segment string) bool {
	if segment == "" || segment == "." || segment == ".." || strings.Contains(segment, "/") || strings.Contains(segment, `\`) {
		return false
	}
	unescaped, err := url.PathUnescape(segment)
	if err != nil || unescaped == "" || unescaped == "." || unescaped == ".." || strings.Contains(unescaped, "/") || strings.Contains(unescaped, `\`) {
		return false
	}
	return true
}

func (c HTTPClient) doYAML(
	ctx context.Context,
	target TargetConfig,
	endpoint string,
	query url.Values,
	out any,
	result *CollectionResult,
	resourceClass string,
) (bool, error) {
	return c.do(ctx, target, endpoint, query, nil, func(body io.Reader) error {
		return yaml.NewDecoder(body).Decode(out)
	}, result, resourceClass)
}

func (c HTTPClient) do(
	ctx context.Context,
	target TargetConfig,
	endpoint string,
	query url.Values,
	out any,
	decode func(io.Reader) error,
	result *CollectionResult,
	resourceClass string,
) (bool, error) {
	if !isAllowedMetadataEndpoint(endpoint) {
		return false, fmt.Errorf("loki endpoint %q is forbidden by metadata-only redaction policy", endpoint)
	}
	var retryStatus func(int) bool
	if isOptionalDegrade502Endpoint(endpoint) {
		retryStatus = rulesRetryStatus
	}
	err := transport.DoJSON(ctx, transport.JSONRequest{
		Provider:    "loki",
		Method:      http.MethodGet,
		BaseURL:     c.baseURL,
		PathPrefix:  target.PathPrefix,
		Endpoint:    endpoint,
		Operation:   lokiOperationForEndpoint(endpoint),
		Query:       query,
		Out:         out,
		Client:      c.httpClient,
		MaxRetries:  maxHTTPRetries,
		RetryStatus: retryStatus,
		Decode:      decode,
		Headers: func(req *http.Request) {
			req.Header.Set("Accept", "application/json, application/yaml")
			if token := strings.TrimSpace(target.Token); token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			if tenant := strings.TrimSpace(target.TenantID); tenant != "" {
				req.Header.Set("X-Scope-OrgID", tenant)
			}
		},
		OnRetry: func(resp *http.Response, _ int) {
			result.Stats.Retries++
			if resp.StatusCode == http.StatusTooManyRequests {
				result.Stats.RateLimits++
			}
		},
		StatusError: func(resp *http.Response) error {
			ok, err := handleStatus(resp, result, resourceClass, endpoint)
			if err != nil {
				return err
			}
			if !ok {
				return transport.ErrStatusHandled
			}
			return nil
		},
	})
	if errors.Is(err, transport.ErrStatusHandled) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func isOptionalDegrade502Endpoint(endpoint string) bool {
	return endpoint == rulesEndpoint || endpoint == alertsEndpoint || endpoint == volumeEndpoint
}

func rulesRetryStatus(statusCode int) bool {
	if statusCode == http.StatusBadGateway {
		return false
	}
	return transport.ShouldRetryStatus(statusCode)
}

func handleStatus(resp *http.Response, result *CollectionResult, resourceClass string, endpoint string) (bool, error) {
	warning := Warning{ResourceClass: resourceClass, Reason: WarningPartial}
	if endpoint == volumeEndpoint {
		warning.ResourceID = volumeWarningID
	}
	switch resp.StatusCode {
	case http.StatusForbidden, http.StatusUnauthorized:
		warning.Reason = WarningPermissionHidden
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		warning.Reason = WarningUnsupported
	case http.StatusTooManyRequests:
		warning.Reason = WarningRateLimited
		result.Stats.RateLimits++
	case http.StatusBadGateway:
		if !isOptionalDegrade502Endpoint(endpoint) {
			return false, LokiError{Provider: "loki", StatusCode: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
		}
		warning.Reason = WarningUnsupported
	default:
		return false, LokiError{Provider: "loki", StatusCode: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
	}
	result.Warnings = append(result.Warnings, warning)
	result.Stats.Partial = true
	return false, nil
}
