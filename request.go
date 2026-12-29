// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/stdio"
)

// maxRequestBytes bounds the Request document read from standard input. The
// host sends the claim, the contract, and the activation config, which are a
// few kilobytes.
const maxRequestBytes = 1 << 20

// Request is the bounded JSON document the host passes to the process. It
// mirrors the host's Request type, including optional W3C trace context.
type Request struct {
	ProtocolVersion string            `json:"protocol_version"`
	Claim           sdk.Claim         `json:"claim"`
	Contract        sdk.Contract      `json:"contract"`
	Config          map[string]any    `json:"config,omitempty"`
	TraceContext    *sdk.TraceContext `json:"trace_context,omitempty"`
}

// SDKRequest converts this process Request into the SDK Request shape
// consumed by eshu-sdk/otel BootstrapCollector.
func (r Request) SDKRequest() sdk.Request {
	return sdk.Request{
		ProtocolVersion: r.ProtocolVersion,
		Claim:           r.Claim,
		Contract:        r.Contract,
		Config:          r.Config,
		TraceContext:    r.TraceContext,
	}
}

// DecodeRequest reads exactly one Request from r. It rejects unknown fields,
// trailing JSON, oversized input, and an unsupported protocol version. The
// error text never quotes the input.
func DecodeRequest(r io.Reader) (Request, error) {
	limited := &io.LimitedReader{R: r, N: maxRequestBytes + 1}
	decoder := json.NewDecoder(limited)
	decoder.DisallowUnknownFields()
	var request Request
	if err := decoder.Decode(&request); err != nil {
		if limited.N <= 0 {
			return Request{}, fmt.Errorf("decode SDK request: input exceeds %d bytes", maxRequestBytes)
		}
		return Request{}, fmt.Errorf("decode SDK request: %w", requestDecodeCause(err))
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Request{}, errors.New("decode SDK request: trailing JSON value")
	}
	if limited.N <= 0 {
		return Request{}, fmt.Errorf("decode SDK request: input exceeds %d bytes", maxRequestBytes)
	}
	if err := stdio.RequireProtocol(request.ProtocolVersion, sdk.ProtocolVersionV1Alpha1); err != nil {
		return Request{}, fmt.Errorf("decode SDK request: %w", redactedError{
			msg: "unsupported protocol_version",
			err: err,
		})
	}
	if err := request.TraceContext.Validate(); err != nil {
		return Request{}, fmt.Errorf("decode SDK request: %w", redactedError{
			msg: "invalid trace_context",
			err: err,
		})
	}
	return request, nil
}

// redactedError carries a message that never quotes untrusted input while
// keeping the underlying cause on the chain, so callers can still match
// *json.SyntaxError and *json.UnmarshalTypeError with errors.As.
type redactedError struct {
	msg string
	err error
}

// Error returns the redacted message.
func (e redactedError) Error() string { return e.msg }

// Unwrap returns the underlying cause.
func (e redactedError) Unwrap() error { return e.err }

// requestDecodeCause keeps the JSON error category and drops any quoted value
// from the message while leaving the original error on the chain.
func requestDecodeCause(err error) error {
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) {
		return redactedError{msg: fmt.Sprintf("invalid JSON at byte %d", syntax.Offset), err: err}
	}
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		return redactedError{msg: fmt.Sprintf("field %q has the wrong type", typeErr.Field), err: err}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return redactedError{msg: "input ended early", err: err}
	}
	return redactedError{msg: "invalid request", err: err}
}
