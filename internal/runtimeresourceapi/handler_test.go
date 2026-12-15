package runtimeresourceapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/apierror"
	"github.com/mcpdev80/baseharbor/internal/runtimeoperation"
)

type allowAuthorizer struct{}

func (allowAuthorizer) AuthorizeRuntimeOperation(string, string, string, string) error { return nil }

type denyAuthorizer struct{}

func (denyAuthorizer) AuthorizeRuntimeOperation(string, string, string, string) error {
	return errors.New("denied")
}

var testExecutor = runtimeoperation.ExecutorFunc(func(context.Context, runtimeoperation.Request) (runtimeoperation.Result, error) {
	return runtimeoperation.Result{}, nil
})

func TestAsyncCreateAndOperationStatus(t *testing.T) {
	release := make(chan struct{})
	manager, err := runtimeoperation.New(t.TempDir(), map[string]runtimeoperation.Executor{
		"object-storage.s3\x00runtime.create": runtimeoperation.ExecutorFunc(func(ctx context.Context, request runtimeoperation.Request) (runtimeoperation.Result, error) {
			select {
			case <-release:
				return runtimeoperation.Result{ResourceID: "object-storage.s3/" + request.ResourceName}, nil
			case <-ctx.Done():
				return runtimeoperation.Result{}, ctx.Err()
			}
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	h, err := New("demo", manager, allowAuthorizer{}, testExecutor)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/runtime/v1/resources", strings.NewReader(`{"capability":"object-storage.s3","name":"user-4711"}`))
	req.Header.Set("Idempotency-Key", "tenant-4711-storage")
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != http.StatusAccepted {
		t.Fatalf("create status = %d body=%s", res.Code, res.Body.String())
	}
	var accepted map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	id, _ := accepted["id"].(string)
	if id == "" {
		t.Fatalf("operation id missing: %#v", accepted)
	}

	waitHTTPState(t, h, id, "running")
	close(release)
	waitHTTPState(t, h, id, "succeeded")

	replay := httptest.NewRequest(http.MethodPost, "/runtime/v1/resources", strings.NewReader(`{"capability":"object-storage.s3","name":"user-4711"}`))
	replay.Header.Set("Idempotency-Key", "tenant-4711-storage")
	replayRes := httptest.NewRecorder()
	h.ServeHTTP(replayRes, replay)
	if replayRes.Code != http.StatusOK || !strings.Contains(replayRes.Body.String(), id) {
		t.Fatalf("idempotent replay = %d %s", replayRes.Code, replayRes.Body.String())
	}
}

func TestCreateRequiresAuthorizationAndIdempotency(t *testing.T) {
	manager, err := runtimeoperation.New(t.TempDir(), map[string]runtimeoperation.Executor{
		"object-storage.s3\x00runtime.create": runtimeoperation.ExecutorFunc(func(context.Context, runtimeoperation.Request) (runtimeoperation.Result, error) {
			return runtimeoperation.Result{}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	denied, err := New("demo", manager, denyAuthorizer{}, testExecutor)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/runtime/v1/resources", bytes.NewBufferString(`{"capability":"object-storage.s3","name":"tenant"}`))
	req.Header.Set("Idempotency-Key", "key")
	res := httptest.NewRecorder()
	denied.ServeHTTP(res, req)
	if res.Code != http.StatusForbidden {
		t.Fatalf("denied status = %d", res.Code)
	}

	allowed, err := New("demo", manager, allowAuthorizer{}, testExecutor)
	if err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/runtime/v1/resources", bytes.NewBufferString(`{"capability":"object-storage.s3","name":"tenant"}`))
	res = httptest.NewRecorder()
	allowed.ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("missing idempotency status = %d", res.Code)
	}
}

func waitHTTPState(t *testing.T, h http.Handler, id, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		req := httptest.NewRequest(http.MethodGet, "/runtime/v1/operations/"+id, nil)
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("operation status = %d body=%s", res.Code, res.Body.String())
		}
		if strings.Contains(res.Body.String(), `"state":"`+want+`"`) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("operation %s did not reach %s", id, want)
}

func TestCrossApplicationResourceAccessFailsClosed(t *testing.T) {
	executorCalls := 0
	executor := runtimeoperation.ExecutorFunc(func(_ context.Context, request runtimeoperation.Request) (runtimeoperation.Result, error) {
		executorCalls++
		return runtimeoperation.Result{
			ResourceID: "res-s3-owned-by-alpha",
			Binding: map[string]any{
				"endpoint":          "http://seaweedfs:8333",
				"bucket":            "alpha-bucket",
				"access_key_id":     "scoped-access",
				"secret_access_key": "scoped-secret",
			},
		}, nil
	})
	manager, err := runtimeoperation.New(t.TempDir(), map[string]runtimeoperation.Executor{
		"object-storage.s3/v1\x00runtime.create": executor,
		"object-storage.s3/v1\x00runtime.delete": executor,
	})
	if err != nil {
		t.Fatal(err)
	}
	alpha, err := New("alpha", manager, allowAuthorizer{}, executor)
	if err != nil {
		t.Fatal(err)
	}
	create := httptest.NewRequest(http.MethodPost, "/runtime/v1/resources", strings.NewReader(`{"capability":"object-storage.s3/v1","name":"assets"}`))
	create.Header.Set("Idempotency-Key", "alpha-assets")
	createRes := httptest.NewRecorder()
	alpha.ServeHTTP(createRes, create)
	if createRes.Code != http.StatusAccepted {
		t.Fatalf("alpha create status = %d body=%s", createRes.Code, createRes.Body.String())
	}
	var accepted map[string]any
	if err := json.Unmarshal(createRes.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	operationID, _ := accepted["id"].(string)
	waitHTTPState(t, alpha, operationID, "succeeded")

	beta, err := New("beta", manager, allowAuthorizer{}, executor)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method string
		path   string
	}{
		{method: http.MethodGet, path: "/runtime/v1/resources/res-s3-owned-by-alpha"},
		{method: http.MethodGet, path: "/runtime/v1/resources/res-s3-owned-by-alpha/binding"},
		{method: http.MethodDelete, path: "/runtime/v1/resources/res-s3-owned-by-alpha"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		if tc.method == http.MethodDelete {
			req.Header.Set("Idempotency-Key", "cross-app-delete")
		}
		res := httptest.NewRecorder()
		beta.ServeHTTP(res, req)
		if res.Code != http.StatusNotFound {
			t.Fatalf("%s %s status = %d body=%s", tc.method, tc.path, res.Code, res.Body.String())
		}
	}

	if executorCalls != 1 {
		t.Fatalf("cross-application access reached executor: calls=%d want=1", executorCalls)
	}
}

type serviceAuthorizer struct{}

func (serviceAuthorizer) AuthorizeRuntimeOperation(app, service, capability, operation string) error {
	if app != "demo" || service != "api" || capability != "metrics/v1" || operation != "runtime.create" {
		return errors.New("denied")
	}
	return nil
}

func TestRuntimeResourceAuthorizationIsServiceScoped(t *testing.T) {
	manager, err := runtimeoperation.New(t.TempDir(), map[string]runtimeoperation.Executor{
		"metrics/v1\x00runtime.create": runtimeoperation.ExecutorFunc(func(context.Context, runtimeoperation.Request) (runtimeoperation.Result, error) {
			return runtimeoperation.Result{ResourceID: "metrics/application"}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	h, err := New("demo", manager, serviceAuthorizer{}, testExecutor)
	if err != nil {
		t.Fatal(err)
	}

	makeRequest := func(service string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/runtime/v1/resources", strings.NewReader(`{"capability":"metrics/v1","name":"application"}`))
		req.Header.Set("Idempotency-Key", "metrics-"+service)
		req = WithRuntimeService(req, service)
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		return res
	}
	if res := makeRequest("worker"); res.Code != http.StatusForbidden {
		t.Fatalf("worker status = %d body=%s", res.Code, res.Body.String())
	}
	res := makeRequest("api")
	if res.Code != http.StatusAccepted {
		t.Fatalf("api status = %d body=%s", res.Code, res.Body.String())
	}
	var accepted map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	operationID, _ := accepted["id"].(string)
	if operationID == "" {
		t.Fatalf("operation id missing: %s", res.Body.String())
	}
	waitHTTPState(t, h, operationID, "succeeded")
}

// runtimeErrorCase captures one distinct error class with the request that triggers
// it, the expected canonical envelope and HTTP status.
type runtimeErrorCase struct {
	name     string
	request  func(*testing.T, *Handler) *http.Request
	status   int
	code     string
	notFound []string
}

// assertCanonicalEnvelope proves the response uses the canonical apierror.Error
// envelope ({code, message}), the expected status, that the expected code is
// present, and that Cause/Status are never serialized.
func assertCanonicalEnvelope(t *testing.T, res *httptest.ResponseRecorder, wantStatus int, wantCode string, notFound ...string) {
	t.Helper()
	if res.Code != wantStatus {
		t.Fatalf("status = %d want %d body=%s", res.Code, wantStatus, res.Body.String())
	}
	var got apierror.Error
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
		t.Fatalf("envelope is not canonical apierror.Error: %v body=%s", err, res.Body.String())
	}
	if got.Code != apierror.Code(wantCode) {
		t.Fatalf("code = %q want %q body=%s", got.Code, wantCode, res.Body.String())
	}
	if got.Status != 0 {
		t.Fatalf("serialized Status leaked into envelope: %d (Status must be ignored via json:\"-\")", got.Status)
	}
	for _, field := range []string{"type", "title", "status", "detail", "cause"} {
		if strings.Contains(res.Body.String(), `"`+field+`"`) {
			t.Fatalf("RFC-7807 field %q leaked into envelope: %s", field, res.Body.String())
		}
	}
	for _, sub := range notFound {
		if strings.Contains(res.Body.String(), sub) {
			t.Fatalf("internal cause leaked into client envelope: %s", res.Body.String())
		}
	}
}

func TestRuntimeResourceErrorEnvelopePerClass(t *testing.T) {
	cases := []runtimeErrorCase{
		{
			name:   "missing idempotency key",
			status: http.StatusBadRequest,
			code:   string(apierror.CodeBadRequest),
			request: func(_ *testing.T, h *Handler) *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/runtime/v1/resources", strings.NewReader(`{"capability":"object-storage.s3/v1","name":"tenant"}`))
				return req
			},
		},
		{
			name:   "invalid resource request unknown field",
			status: http.StatusBadRequest,
			code:   string(apierror.CodeBadRequest),
			request: func(_ *testing.T, h *Handler) *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/runtime/v1/resources",
					bytes.NewBufferString(`{"capability":"object-storage.s3/v1","name":"tenant","extra":1}`))
				req.Header.Set("Idempotency-Key", "key")
				return req
			},
		},
		{
			name:   "invalid resource request missing capability",
			status: http.StatusBadRequest,
			code:   string(apierror.CodeBadRequest),
			request: func(_ *testing.T, h *Handler) *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/runtime/v1/resources", strings.NewReader(`{"name":"tenant"}`))
				req.Header.Set("Idempotency-Key", "key")
				return req
			},
		},
		{
			name:   "forbidden by authorization",
			status: http.StatusForbidden,
			code:   string(apierror.CodeForbidden),
			request: func(_ *testing.T, h *Handler) *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/runtime/v1/resources",
					bytes.NewBufferString(`{"capability":"object-storage.s3/v1","name":"tenant"}`))
				req.Header.Set("Idempotency-Key", "key")
				return req
			},
		},
		{
			name:   "unsupported capability operation",
			status: http.StatusUnprocessableEntity,
			code:   string(apierror.CodeUnprocessableEntity),
			request: func(_ *testing.T, h *Handler) *http.Request {
				// metrics/v1 has no registered executor, so Submit surfaces
				// "unsupported capability operation" without leaking the cause text.
				req := httptest.NewRequest(http.MethodPost, "/runtime/v1/resources",
					strings.NewReader(`{"capability":"metrics/v1","name":"application"}`))
				req.Header.Set("Idempotency-Key", "metrics-key")
				return req
			},
			notFound: []string{"unsupported capability operation metrics/v1"},
		},
		{
			name:   "resource not found",
			status: http.StatusNotFound,
			code:   string(apierror.CodeNotFound),
			request: func(_ *testing.T, h *Handler) *http.Request {
				return httptest.NewRequest(http.MethodGet, "/runtime/v1/resources/does-not-exist", nil)
			},
		},
		{
			name:   "operation not found",
			status: http.StatusNotFound,
			code:   string(apierror.CodeNotFound),
			request: func(_ *testing.T, h *Handler) *http.Request {
				return httptest.NewRequest(http.MethodGet, "/runtime/v1/operations/missing", nil)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			manager, err := runtimeoperation.New(t.TempDir(), map[string]runtimeoperation.Executor{
				"object-storage.s3/v1\x00runtime.create": runtimeoperation.ExecutorFunc(func(context.Context, runtimeoperation.Request) (runtimeoperation.Result, error) {
					return runtimeoperation.Result{ResourceID: "res-1"}, nil
				}),
				"object-storage.s3/v1\x00runtime.delete": runtimeoperation.ExecutorFunc(func(context.Context, runtimeoperation.Request) (runtimeoperation.Result, error) {
					return runtimeoperation.Result{ResourceID: "res-1"}, nil
				}),
			})
			if err != nil {
				t.Fatal(err)
			}

			var h *Handler
			switch tc.code {
			case string(apierror.CodeForbidden):
				h, err = New("demo", manager, denyAuthorizer{}, testExecutor)
			default:
				h, err = New("demo", manager, allowAuthorizer{}, testExecutor)
			}
			if err != nil {
				t.Fatal(err)
			}

			res := httptest.NewRecorder()
			h.ServeHTTP(res, tc.request(t, h))
			assertCanonicalEnvelope(t, res, tc.status, tc.code, tc.notFound...)
		})
	}
}

func TestUnprocessableEntityDefaultTaxonomy(t *testing.T) {
	err := apierror.New(apierror.CodeUnprocessableEntity, "", 0)
	if err.Code != apierror.CodeUnprocessableEntity {
		t.Fatalf("default code = %q want %q", err.Code, apierror.CodeUnprocessableEntity)
	}
	if err.Status != http.StatusUnprocessableEntity {
		t.Fatalf("default status = %d want %d", err.Status, http.StatusUnprocessableEntity)
	}
	if err.Message != "unprocessable request" {
		t.Fatalf("default message = %q want %q", err.Message, "unprocessable request")
	}
}

// TestRuntimeResourceUnsupportedCapabilityDoesNotLeakCause proves the unsupported
// capability operation response carries the canonical unprocessable envelope and
// never serializes the wrapped cause text.
func TestRuntimeResourceUnsupportedCapabilityDoesNotLeakCause(t *testing.T) {
	const leaked = "unsupported capability operation metrics/v1 runtime.create"
	manager, err := runtimeoperation.New(t.TempDir(), map[string]runtimeoperation.Executor{
		"object-storage.s3/v1\x00runtime.create": runtimeoperation.ExecutorFunc(func(context.Context, runtimeoperation.Request) (runtimeoperation.Result, error) {
			return runtimeoperation.Result{}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	h, err := New("demo", manager, allowAuthorizer{}, testExecutor)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/runtime/v1/resources",
		strings.NewReader(`{"capability":"metrics/v1","name":"application"}`))
	req.Header.Set("Idempotency-Key", "metrics-key")
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)

	assertCanonicalEnvelope(t, res,
		http.StatusUnprocessableEntity, string(apierror.CodeUnprocessableEntity), leaked)
}

// TestCanonicalEnvelopeBodyShape proves the serialized body is exactly the
// canonical apierror.Error envelope: only code and message keys, in that order,
// with no RFC-7807 fields and no serialized Status/Cause.
func TestCanonicalEnvelopeBodyShape(t *testing.T) {
	manager, err := runtimeoperation.New(t.TempDir(), map[string]runtimeoperation.Executor{
		"object-storage.s3/v1\x00runtime.create": runtimeoperation.ExecutorFunc(func(context.Context, runtimeoperation.Request) (runtimeoperation.Result, error) {
			return runtimeoperation.Result{}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	h, err := New("demo", manager, denyAuthorizer{}, testExecutor)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/runtime/v1/resources",
		bytes.NewBufferString(`{"capability":"object-storage.s3/v1","name":"tenant"}`))
	req.Header.Set("Idempotency-Key", "key")
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)

	const want = `{"code":"forbidden","message":"runtime operation not allowed"}` + "\n"
	if res.Body.String() != want {
		t.Fatalf("envelope body = %q want %q", res.Body.String(), want)
	}
	for _, forbidden := range []string{`"type"`, `"title"`, `"status"`, `"detail"`, `"cause"`, `"status":403`} {
		if strings.Contains(res.Body.String(), forbidden) {
			t.Fatalf("forbidden key present in envelope: %s", res.Body.String())
		}
	}
}

func TestCreateStorageFailureUsesCanonicalInternalEnvelope(t *testing.T) {
	stateDir := t.TempDir()
	manager, err := runtimeoperation.New(stateDir, map[string]runtimeoperation.Executor{
		"object-storage.s3/v1\x00runtime.create": runtimeoperation.ExecutorFunc(func(context.Context, runtimeoperation.Request) (runtimeoperation.Result, error) {
			return runtimeoperation.Result{ResourceID: "res-1"}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	// An existing directory at the persistence filename makes the real atomic
	// persistence rename fail before the executor is launched.
	if err := os.Mkdir(filepath.Join(stateDir, "operations.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	h, err := New("demo", manager, allowAuthorizer{}, testExecutor)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/runtime/v1/resources", strings.NewReader(`{"capability":"object-storage.s3/v1","name":"tenant"}`))
	request.Header.Set("Idempotency-Key", "tenant-create")
	response := httptest.NewRecorder()
	h.ServeHTTP(response, request)

	assertCanonicalEnvelope(t, response, http.StatusInternalServerError, string(apierror.CodeInternal), stateDir)
	if response.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("content type = %q want application/json", response.Header().Get("Content-Type"))
	}
	var got apierror.Error
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Message != "runtime operation failed" {
		t.Fatalf("safe internal message = %q", got.Message)
	}
}

func TestFailedOperationKeepsNestedProblemEnvelope(t *testing.T) {
	manager, err := runtimeoperation.New(t.TempDir(), map[string]runtimeoperation.Executor{
		"object-storage.s3/v1\x00runtime.create": runtimeoperation.ExecutorFunc(func(context.Context, runtimeoperation.Request) (runtimeoperation.Result, error) {
			return runtimeoperation.Result{}, errors.New("provider operation failed")
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	h, err := New("demo", manager, allowAuthorizer{}, testExecutor)
	if err != nil {
		t.Fatal(err)
	}
	create := httptest.NewRequest(http.MethodPost, "/runtime/v1/resources", strings.NewReader(`{"capability":"object-storage.s3/v1","name":"tenant"}`))
	create.Header.Set("Idempotency-Key", "tenant-create")
	created := httptest.NewRecorder()
	h.ServeHTTP(created, create)
	if created.Code != http.StatusAccepted {
		t.Fatalf("create status = %d body=%s", created.Code, created.Body.String())
	}
	var accepted struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	if accepted.ID == "" {
		t.Fatalf("operation id missing: %s", created.Body.String())
	}
	waitHTTPState(t, h, accepted.ID, "failed")

	request := httptest.NewRequest(http.MethodGet, "/runtime/v1/operations/"+accepted.ID, nil)
	response := httptest.NewRecorder()
	h.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("operation lookup status = %d body=%s", response.Code, response.Body.String())
	}
	var operation struct {
		State string `json:"state"`
		Error struct {
			Type   string `json:"type"`
			Title  string `json:"title"`
			Status int    `json:"status"`
			Detail string `json:"detail"`
		} `json:"error"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &operation); err != nil {
		t.Fatal(err)
	}
	if operation.State != "failed" || operation.Error.Type != "about:blank" ||
		operation.Error.Title != "runtime operation failed" ||
		operation.Error.Status != http.StatusInternalServerError ||
		operation.Error.Detail != "provider operation failed" {
		t.Fatalf("nested operation Problem changed: %#v body=%s", operation, response.Body.String())
	}
}
