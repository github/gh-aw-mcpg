package httputil

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadLimitedBodyBoundaries(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		max     int64
		wantErr error
	}{
		{name: "under limit", body: "ab", max: 3},
		{name: "at limit", body: "abc", max: 3},
		{name: "over limit", body: "abcd", max: 3, wantErr: ErrBodyTooLarge},
		{name: "empty at zero limit", max: 0},
		{name: "nonempty at zero limit", body: "a", max: 0, wantErr: ErrBodyTooLarge},
		{name: "maximum limit", body: "abc", max: math.MaxInt64},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reader := &trackingReadCloser{Reader: strings.NewReader(tt.body)}
			body, err := ReadLimitedBody(reader, tt.max)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				assert.Nil(t, body)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.body, string(body))
			}
			assert.False(t, reader.closed)
		})
	}
}

func TestReadLimitedBodyErrors(t *testing.T) {
	body, err := ReadLimitedBody(&failReader{}, 10)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.Nil(t, body)

	body, err = ReadLimitedBody(strings.NewReader("abc"), -1)
	require.ErrorContains(t, err, "invalid body size limit")
	assert.Nil(t, body)
}

func TestReadLimitedBodyStopsAfterSentinel(t *testing.T) {
	reader := strings.NewReader("abcdef")
	body, err := ReadLimitedBody(reader, 3)
	require.ErrorIs(t, err, ErrBodyTooLarge)
	assert.Nil(t, body)
	assert.Equal(t, 2, reader.Len())
}

func newResponse(statusCode int, body string) *http.Response {
	return &http.Response{
		StatusCode: statusCode,
		Body:       io.NopCloser(bytes.NewBufferString(body)),
	}
}

func TestReadLimitedBody(t *testing.T) {
	tests := []struct {
		name  string
		body  string
		max   int64
		want  string
		large bool
	}{
		{"under limit", "abc", 4, "abc", false},
		{"at limit", "abcd", 4, "abcd", false},
		{"over limit", "abcdef", 4, "", true},
		{"empty at zero", "", 0, "", false},
		{"nonempty at zero", "a", 0, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			source := bytes.NewBufferString(tt.body)
			body := &trackingReadCloser{Reader: source}
			got, err := ReadLimitedBody(body, tt.max)
			if tt.large {
				require.ErrorIs(t, err, ErrBodyTooLarge)
				assert.Nil(t, got)
				assert.Equal(t, len(tt.body)-int(tt.max)-1, source.Len())
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.want, string(got))
			}
			assert.False(t, body.closed)
		})
	}
	t.Run("reader error", func(t *testing.T) {
		_, err := ReadLimitedBody(&failReader{}, 4)
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	})
	t.Run("invalid limit", func(t *testing.T) {
		_, err := ReadLimitedBody(bytes.NewReader(nil), -1)
		require.Error(t, err)
	})
}

func TestReadResponseBody(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		body      string
		wantBody  string
		wantErr   string
		wantNoErr bool
	}{
		{
			name:      "success 200",
			status:    http.StatusOK,
			body:      `{"ok":true}`,
			wantBody:  `{"ok":true}`,
			wantNoErr: true,
		},
		{
			name:      "success 201",
			status:    http.StatusCreated,
			body:      `created`,
			wantBody:  `created`,
			wantNoErr: true,
		},
		{
			name:      "success 302 redirect",
			status:    http.StatusFound,
			body:      `redirect`,
			wantBody:  `redirect`,
			wantNoErr: true,
		},
		{
			name:    "error 400",
			status:  http.StatusBadRequest,
			body:    `bad request`,
			wantErr: "GitHub API returned HTTP 400",
		},
		{
			name:    "error 404",
			status:  http.StatusNotFound,
			body:    `not found`,
			wantErr: "GitHub API returned HTTP 404",
		},
		{
			name:    "error 500",
			status:  http.StatusInternalServerError,
			body:    `server error`,
			wantErr: "GitHub API returned HTTP 500",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := newResponse(tt.status, tt.body)
			body, err := ReadResponseBody(resp, "GitHub API")

			if tt.wantNoErr {
				require.NoError(t, err)
				assert.Equal(t, tt.wantBody, string(body))
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.Nil(t, body)
			}
		})
	}
}

func TestReadResponseBody_ReadError(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(&failReader{}),
	}
	body, err := ReadResponseBody(resp, "test")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to read test response")
	assert.Nil(t, body)
}

func TestReadResponseBody_NilResponse(t *testing.T) {
	body, err := ReadResponseBody(nil, "test context")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nil response")
	assert.Nil(t, body)
}

func TestReadResponseBody_NilBody(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       nil,
	}
	body, err := ReadResponseBody(resp, "test context")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "response body is nil")
	assert.Nil(t, body)
}

func TestReadResponseBody_ClosesBody(t *testing.T) {
	body := &trackingReadCloser{Reader: bytes.NewBufferString(`{"ok":true}`)}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       body,
	}

	got, err := ReadResponseBody(resp, "test")
	require.NoError(t, err)
	assert.Equal(t, `{"ok":true}`, string(got))
	assert.True(t, body.closed)
}

// ReadResponseBodyStrict reads the full body from an HTTP response, closes it,
// and checks that the status code equals expectedStatus exactly. If the status
// code does not match, it returns an error that includes the response body for
// diagnostics. The response body is always closed before returning.
//
// This variant is retained as a test hook for exact status matching and body
// diagnostics; production callers use ReadResponseBody.
func ReadResponseBodyStrict(resp *http.Response, expectedStatus int, context string) ([]byte, error) {
	logHTTP.Printf("ReadResponseBodyStrict: context=%s, expectedStatus=%d", context, expectedStatus)
	body, err := readResponseBody(resp, context, "ReadResponseBodyStrict")
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != expectedStatus {
		logHTTP.Printf("ReadResponseBodyStrict: unexpected status: context=%s, got=%d, expected=%d, bodyLen=%d", context, resp.StatusCode, expectedStatus, len(body))
		return nil, fmt.Errorf("%s returned HTTP %d: %s", context, resp.StatusCode, string(body))
	}

	logHTTP.Printf("ReadResponseBodyStrict: success: context=%s, status=%d, bodyLen=%d", context, resp.StatusCode, len(body))
	return body, nil
}

func TestReadResponseBodyStrict(t *testing.T) {
	tests := []struct {
		name           string
		status         int
		expectedStatus int
		body           string
		wantBody       string
		wantErr        string
		wantNoErr      bool
	}{
		{
			name:           "exact match 200",
			status:         http.StatusOK,
			expectedStatus: http.StatusOK,
			body:           `{"token":"abc"}`,
			wantBody:       `{"token":"abc"}`,
			wantNoErr:      true,
		},
		{
			name:           "exact match 201",
			status:         http.StatusCreated,
			expectedStatus: http.StatusCreated,
			body:           `created`,
			wantBody:       `created`,
			wantNoErr:      true,
		},
		{
			name:           "mismatch 201 vs 200",
			status:         http.StatusCreated,
			expectedStatus: http.StatusOK,
			body:           `unexpected`,
			wantErr:        "OIDC returned HTTP 201: unexpected",
		},
		{
			name:           "error 403 includes body",
			status:         http.StatusForbidden,
			expectedStatus: http.StatusOK,
			body:           `{"error":"forbidden"}`,
			wantErr:        `OIDC returned HTTP 403: {"error":"forbidden"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := newResponse(tt.status, tt.body)
			body, err := ReadResponseBodyStrict(resp, tt.expectedStatus, "OIDC")

			if tt.wantNoErr {
				require.NoError(t, err)
				assert.Equal(t, tt.wantBody, string(body))
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.Nil(t, body)
			}
		})
	}
}

func TestReadResponseBodyStrict_ReadError(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(&failReader{}),
	}
	body, err := ReadResponseBodyStrict(resp, http.StatusOK, "test")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to read test response")
	assert.Nil(t, body)
}

func TestReadResponseBodyStrict_NilResponse(t *testing.T) {
	body, err := ReadResponseBodyStrict(nil, http.StatusOK, "test context")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nil response")
	assert.Nil(t, body)
}

func TestReadResponseBodyStrict_NilBody(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       nil,
	}
	body, err := ReadResponseBodyStrict(resp, http.StatusOK, "test context")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "response body is nil")
	assert.Nil(t, body)
}

func TestReadResponseBodyStrict_ClosesBodyOnStatusMismatch(t *testing.T) {
	body := &trackingReadCloser{Reader: bytes.NewBufferString(`unexpected`)}
	resp := &http.Response{
		StatusCode: http.StatusCreated,
		Body:       body,
	}

	got, err := ReadResponseBodyStrict(resp, http.StatusOK, "test")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "test returned HTTP 201: unexpected")
	assert.Nil(t, got)
	assert.True(t, body.closed)
}

type failReader struct{}

func (f *failReader) Read([]byte) (int, error) {
	return 0, io.ErrUnexpectedEOF
}

type trackingReadCloser struct {
	io.Reader
	closed bool
}

func (t *trackingReadCloser) Close() error {
	t.closed = true
	return nil
}

type failCloser struct {
	io.Reader
}

func (f *failCloser) Close() error {
	return errors.New("close failed")
}

func TestReadResponseBody_CloseError(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       &failCloser{Reader: bytes.NewBufferString(`{"ok":true}`)},
	}
	body, err := ReadResponseBody(resp, "test")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to close test response body")
	assert.Nil(t, body)
}

func TestReadResponseBodyStrict_CloseError(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       &failCloser{Reader: bytes.NewBufferString(`{"ok":true}`)},
	}
	body, err := ReadResponseBodyStrict(resp, http.StatusOK, "test")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to close test response body")
	assert.Nil(t, body)
}
