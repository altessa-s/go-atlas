// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package writer

import (
	"bytes"
	"context"
	"errors"
	"math"
	"net/http"
	"sync"

	"github.com/altessa-s/go-atlas-net/httpx"
	"github.com/altessa-s/go-atlas/internal/diagnostics"
	"github.com/altessa-s/go-atlas/internal/transport/respwriter"
	"github.com/altessa-s/go-atlas/transport/http/server/codec"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
	coreio "github.com/altessa-s/go-atlas-core/io"
)

// Sentinel errors for [Writer] and [ReadWriter] operations.
var (
	// ErrNoCodecAvailable is returned by [Writer.Read] and [Writer.Write] when
	// no codec in the [codec.Registry] matches the request Content-Type or
	// Accept header.
	ErrNoCodecAvailable = errors.New("no codec available for content type")

	// ErrReadBody is returned by [Writer.Read] (and [ReadWriter.Read]) when
	// the request body cannot be read from the underlying [io.Reader].
	ErrReadBody = errors.New("error reading request body")

	// ErrUnmarshal is returned by [Writer.Read] (and [ReadWriter.Read]) when
	// the codec fails to decode the request body into the target value.
	ErrUnmarshal = errors.New("error unmarshaling request body")

	// ErrNilResponseWriter is returned by [Writer.Write], [Writer.WriteError],
	// and [Writer.WriteStream] when the http.ResponseWriter argument is nil.
	ErrNilResponseWriter = errors.New("http.ResponseWriter cannot be nil")

	// ErrNilRequest is returned by [Writer.Read], [Writer.Write], [Writer.WriteError],
	// and [Writer.WriteStream] when the *http.Request argument is nil.
	ErrNilRequest = errors.New("http.Request cannot be nil")

	// ErrNilOutput is returned by [Writer.Read] (and [ReadWriter.Read]) when
	// the output parameter is nil.
	ErrNilOutput = errors.New("output parameter cannot be nil")

	// ErrBodySizeLimitExceeded is returned by [Writer.Read] when the request
	// body exceeds the limit configured via [WithMaxBodySize] (default
	// [DefaultMaxBodySize]) or an upstream [http.MaxBytesReader] limit.
	// [Writer.WriteError] maps it to 413 Request Entity Too Large when no
	// status code is given.
	ErrBodySizeLimitExceeded = errors.New("request body size limit exceeded")
)

// Writer handles HTTP response writing with content negotiation.
// Create instances with [New]. The response envelope is determined by the
// configured [Builder] (default [Default]).
//
// Writer is safe for concurrent use from multiple goroutines. Each method
// operates independently on its input parameters and the underlying
// [codec.Registry] is also thread-safe. However, callers must ensure that
// the http.ResponseWriter and *http.Request for a single request are not
// accessed concurrently.
type Writer struct {
	options *options
}

// New creates a new [Writer] with the given options. If no options are
// specified, the [codec.DefaultRegistry] and [Default] response builder are used.
func New(opts ...Option) *Writer {
	return &Writer{options: newOptions(opts...)}
}

// Write writes a response with content negotiation.
// Returns ErrNilResponseWriter or ErrNilRequest if arguments are nil.
func (wr *Writer) Write(w http.ResponseWriter, r *http.Request, data any) error {
	return wr.write(w, r, data, 0)
}

func (wr *Writer) write(w http.ResponseWriter, r *http.Request, data any, status int) error {
	if w == nil {
		return ErrNilResponseWriter
	}
	if r == nil {
		return ErrNilRequest
	}

	data, ok, err := wr.sanitize(w, r, data)
	if !ok {
		return err
	}

	structuredResponse, statusCode := wr.options.responseBuilder.Build(r, data)
	if status > 0 {
		statusCode = status
	}

	encoder, mimeType, err := wr.negotiateEncoder(r)
	if err != nil {
		return wr.writeError(w, r, err, http.StatusNotAcceptable)
	}

	// Encode response
	body, err := encoder.Encode(structuredResponse)
	if err != nil {
		// Preserve an explicit error status if the negotiated codec cannot encode the payload.
		errorStatus := http.StatusInternalServerError
		if status >= http.StatusBadRequest {
			errorStatus = status
		}
		return wr.writeError(w, r, err, errorStatus)
	}

	// Write response (Content-Length is set automatically by http.ResponseWriter)
	w.Header().Set(httpx.ContentType, mimeType+"; charset=utf-8")
	respwriter.MarkStructured(w)
	w.WriteHeader(statusCode)

	// CodeQL: False positive - 'body' is a codec-encoded response structure (JSON/XML/Protobuf),
	// not raw user input. The responseBuilder.Build() method creates a controlled response
	// structure from the handler's return value, which is then encoded to the negotiated format
	// by the codec. The resulting bytes are safe for writing as they're structured data, not HTML.
	// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter
	if _, err = w.Write(body); err != nil { //nolint:gosec // Safe encoded response data
		return coreerrs.WrapOperation(err, "write response body")
	}

	return nil
}

// Read reads and decodes request body into out.
// Returns ErrNilRequest if request is nil, ErrNilOutput if out is nil,
// ErrBodySizeLimitExceeded if body exceeds the configured limit
// ([DefaultMaxBodySize] unless changed with [WithMaxBodySize]).
func (wr *Writer) Read(r *http.Request, out any) error {
	if r == nil {
		return ErrNilRequest
	}
	if out == nil {
		return ErrNilOutput
	}

	// Get Content-Type
	contentType := r.Header.Get(httpx.ContentType)
	if contentType == "" {
		contentType = wr.options.defaultCodec
	}

	// Get decoder
	decoder, ok := wr.options.registry.GetDecoder(contentType)
	if !ok {
		return coreerrs.Wrapf(ErrNoCodecAvailable, contentType)
	}

	// Read body with optional size limit
	body, err := wr.readBody(r)
	if err != nil {
		return err
	}

	// Decode
	if err = decoder.Decode(body, out); err != nil {
		return errors.Join(ErrUnmarshal, err)
	}

	return nil
}

// readBody reads the request body, enforcing the configured size limit.
// A declared Content-Length over the limit is rejected before anything is
// read; a body of unknown or understated length is cut off one byte past
// the limit. Uses a pooled bytes.Buffer to avoid repeated growth
// allocations on every request.
func (wr *Writer) readBody(r *http.Request) ([]byte, error) {
	limit := wr.bodyLimit()
	if limit > 0 && r.ContentLength > limit {
		return nil, ErrBodySizeLimitExceeded
	}

	buf := coreio.GetBuffer()
	defer coreio.PutBuffer(buf)

	// limit+1 overflows at math.MaxInt64, a limit no body can reach anyway.
	if limit > 0 && limit < math.MaxInt64 {
		limitedReader := coreio.NewLimitedReadCloser(r.Body, limit)
		defer func() { _ = limitedReader.Close() }()

		if _, err := buf.ReadFrom(limitedReader); err != nil {
			return nil, readBodyError(err)
		}
		return bytes.Clone(buf.Bytes()), nil
	}

	if _, err := buf.ReadFrom(r.Body); err != nil {
		return nil, readBodyError(err)
	}
	return bytes.Clone(buf.Bytes()), nil
}

// bodyLimit returns the effective request body cap: zero selects
// [DefaultMaxBodySize], a negative value means no cap.
func (wr *Writer) bodyLimit() int64 {
	if wr.options.maxBodySize == 0 {
		return DefaultMaxBodySize
	}
	return wr.options.maxBodySize
}

// readBodyError maps a body read failure to the package sentinels. Both the
// writer's own limit and an [http.MaxBytesReader] installed upstream (the
// bodylimit middleware) report [ErrBodySizeLimitExceeded].
func readBodyError(err error) error {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok || errors.Is(err, coreio.ErrReadLimitExceeded) {
		return ErrBodySizeLimitExceeded
	}
	return errors.Join(ErrReadBody, err)
}

// WriteError writes an error response with optional status code.
// If no status code is provided, the status comes from the error's
// [HTTPStatuser] (or the configured [Builder]), 413 Request Entity Too Large
// for [ErrBodySizeLimitExceeded], and 500 Internal Server Error otherwise.
// The message is resolved for the status that is sent.
func (wr *Writer) WriteError(w http.ResponseWriter, r *http.Request, err error, statusCode ...int) error {
	if len(statusCode) == 0 && errors.Is(err, ErrBodySizeLimitExceeded) {
		statusCode = []int{http.StatusRequestEntityTooLarge}
	}
	return wr.writeError(w, r, err, statusCode...)
}

// negotiateEncoder selects encoder based on Accept header.
func (wr *Writer) negotiateEncoder(r *http.Request) (codec.Encoder, string, error) {
	acceptHeader := r.Header.Get(httpx.Accept)

	// Try content negotiation
	if acceptHeader != "" && acceptHeader != "*/*" {
		encoder, mimeType, err := wr.options.registry.Negotiate(acceptHeader)
		if err == nil {
			return encoder, mimeType, nil
		}

		// If fallback is disabled, return the error
		if !wr.options.fallbackOnNegotiationError {
			return nil, "", coreerrs.Wrapf(codec.ErrNoCodecFound, acceptHeader)
		}
	}

	// Fallback to default codec
	encoder, ok := wr.options.registry.GetEncoder(wr.options.defaultCodec)
	if !ok {
		return nil, "", coreerrs.Wrapf(ErrNoCodecAvailable, wr.options.defaultCodec)
	}

	return encoder, wr.options.defaultCodec, nil
}

// writeError writes error response with fallback handling.
func (wr *Writer) writeError(w http.ResponseWriter, r *http.Request, err error, sc ...int) error {
	// Build the error response; an explicit status is part of what the
	// builder sees, so the message is resolved for the status that is sent.
	override := 0
	if len(sc) > 0 && sc[0] > 0 {
		override = sc[0]
		// A nil error stays nil: handlers report a bare status that way.
		if err != nil {
			err = statusOverride{error: err, status: override}
		}
	}
	errorResponse, statusCode := wr.options.responseBuilder.Build(r, err)
	if override > 0 {
		statusCode = override
	}

	// Get encoder
	encoder, mimeType, encErr := wr.negotiateEncoder(r)
	if encErr != nil {
		// Cannot negotiate codec, write plain text error
		w.Header().Set(httpx.ContentType, ContentTypePlainText)
		w.WriteHeader(http.StatusInternalServerError)
		wr.writeFallback(r.Context(), w)
		return coreerrs.WrapOperation(encErr, "negotiate encoder for error response")
	}

	// Encode error response
	body, encErr := encoder.Encode(errorResponse)
	if encErr != nil {
		// Cannot encode error, write plain text
		w.Header().Set(httpx.ContentType, ContentTypePlainText)
		w.WriteHeader(http.StatusInternalServerError)
		wr.writeFallback(r.Context(), w)
		return coreerrs.WrapOperation(encErr, "encode error response")
	}

	// Write error response (Content-Length is set automatically)
	w.Header().Set(httpx.ContentType, mimeType+"; charset=utf-8")
	respwriter.MarkStructured(w)
	w.WriteHeader(statusCode)
	// CodeQL: False positive - 'body' is an encoded error response structure, not user input.
	// The responseBuilder.Build() method creates a controlled error structure that explicitly
	// avoids exposing raw error messages. The extractMessage() method returns only safe,
	// predefined messages (HTTP status text or explicitly allowed messages via Messager interface).
	// The response is then encoded (JSON/XML/etc) by the codec, not written as raw HTML.
	// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter
	_, _ = w.Write(body) //nolint:errcheck,gosec // Best effort for error response, safe encoded data

	return nil
}

// writeFallback writes the default fallback message and logs any write errors.
func (wr *Writer) writeFallback(ctx context.Context, w http.ResponseWriter) {
	// CodeQL: False positive - DefaultFallbackMessage is a compile-time constant string
	// ("Internal Server Error") defined in constants.go, not user input. This is only
	// written as a last resort when the codec itself fails, ensuring clients always
	// receive some response rather than a connection drop.
	// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter
	if _, err := w.Write([]byte(DefaultFallbackMessage)); err != nil { //nolint:gosec // Constant string, not user input
		if wr.options.logger != nil {
			wr.options.logger.WarnContext(ctx, "fallback response write failed", "classification", diagnostics.ErrorClass(err))
		}
	}
}

// ReadWriter combines request reading and response writing into a per-request
// helper. It provides a convenient API for handlers without needing to pass
// http.ResponseWriter and *http.Request to each method.
//
// Create instances via [Writer.NewReadWriter] or [NewReadWriter]. Instances are
// drawn from a [sync.Pool]. The caller of the constructor owns cleanup.
//
// ReadWriter is NOT safe for concurrent use. Each instance must be used only
// within a single HTTP request by a single goroutine.
type ReadWriter interface {
	// Request returns the original *http.Request.
	// Use for accessing URL parameters, headers, context, etc.
	Request() *http.Request

	// ResponseWriter returns the original http.ResponseWriter.
	// Use for low-level operations: setting headers, streaming,
	// Server-Sent Events, etc.
	ResponseWriter() http.ResponseWriter

	// Read decodes the request body into out.
	// Codec is selected based on the Content-Type header.
	// out must be a pointer to a struct for decoding.
	Read(out any) error

	// Write encodes data and writes the response.
	// Codec is selected based on the Accept header (content negotiation).
	Write(data any) error

	// WriteError writes a structured error response.
	// statusCode optionally overrides the HTTP status code.
	WriteError(err error, statusCode ...int) error

	// WriteStream writes a streaming response without buffering.
	// Use for large responses that should not be buffered in memory.
	WriteStream(data any) error
}

// WriteStatus encodes data with rw's configured writer and sends it with the
// given HTTP status. Custom [ReadWriter] implementations can provide a
// WriteStatus(any, int) error method. Otherwise WriteStatus sets the status
// on the underlying response writer before calling rw.Write. A nonpositive
// status leaves the configured writer's status in effect.
func WriteStatus(rw ReadWriter, data any, status int) error {
	if sw, ok := rw.(interface{ WriteStatus(any, int) error }); ok {
		return sw.WriteStatus(data, status)
	}
	if status > 0 {
		w := rw.ResponseWriter()
		respwriter.MarkStructured(w)
		w.WriteHeader(status)
	}
	return rw.Write(data)
}

// readWriter implements ReadWriter interface.
type readWriter struct {
	w       http.ResponseWriter
	r       *http.Request
	writer  *Writer
	cleanup func() // bound once per pooled helper
}

var readWriterPool sync.Pool

// NewReadWriter returns a request helper and a cleanup function. Call cleanup exactly
// once after the final use of the helper.
//
// Parameters:
//   - w: http.ResponseWriter for writing the response
//   - r: *http.Request for reading the request
//   - wr: *Writer with configured codecs and options
//
// Example:
//
//	func handler(w http.ResponseWriter, r *http.Request) {
//	    rw, cleanup := writers.NewReadWriter(w, r, sharedWriter)
//	    defer cleanup()
//	    var input RequestBody
//	    if err := rw.Read(&input); err != nil {
//	        rw.WriteError(err, http.StatusBadRequest)
//	        return
//	    }
//	    rw.Write(response)
//	}
func NewReadWriter(w http.ResponseWriter, r *http.Request, wr *Writer) (ReadWriter, func()) {
	rw, ok := readWriterPool.Get().(*readWriter)
	if !ok {
		rw = &readWriter{}
		rw.cleanup = rw.release
	}
	rw.w = w
	rw.r = r
	rw.writer = wr
	return rw, rw.cleanup
}

// NewReadWriter creates a ReadWriter helper for the given request.
// Call the returned cleanup function exactly once after the final use of the helper.
func (wr *Writer) NewReadWriter(w http.ResponseWriter, r *http.Request) (ReadWriter, func()) {
	return NewReadWriter(w, r, wr)
}

func (rw *readWriter) Request() *http.Request {
	return rw.r
}

func (rw *readWriter) ResponseWriter() http.ResponseWriter {
	return rw.w
}

func (rw *readWriter) Read(out any) error {
	return rw.writer.Read(rw.r, out)
}

func (rw *readWriter) Write(data any) error {
	return rw.writer.Write(rw.w, rw.r, data)
}

func (rw *readWriter) WriteStatus(data any, status int) error {
	return rw.writer.write(rw.w, rw.r, data, status)
}

func (rw *readWriter) WriteError(err error, statusCode ...int) error {
	return rw.writer.WriteError(rw.w, rw.r, err, statusCode...)
}

func (rw *readWriter) WriteStream(data any) error {
	return rw.writer.WriteStream(rw.w, rw.r, data)
}

func (rw *readWriter) release() {
	rw.w = nil
	rw.r = nil
	rw.writer = nil
	readWriterPool.Put(rw)
}

// statusOverride gives err the HTTP status the caller asked for, so a builder
// that reads [HTTPStatuser] resolves the status and the message together.
type statusOverride struct {
	error
	status int
}

func (e statusOverride) HTTPStatus() int { return e.status }
func (e statusOverride) Unwrap() error   { return e.error }
