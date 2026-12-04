package contracts_test

import (
	"reflect"
	"sort"
	"testing"

	runtimeapiv1 "github.com/mcpdev80/baseharbor/spec/runtime-api/v1"
	"go.yaml.in/yaml/v3"
)

func TestRuntimeResourceOpenAPIErrorContract(t *testing.T) {
	var document map[string]any
	if err := yaml.Unmarshal(runtimeapiv1.OpenAPI, &document); err != nil {
		t.Fatalf("parse embedded Runtime API OpenAPI: %v", err)
	}

	paths := objectAt(t, document, "paths")
	operations := []struct {
		method string
		path   string
	}{
		{method: "post", path: "/runtime/v1/resources"},
		{method: "get", path: "/runtime/v1/resources/{resourceId}"},
		{method: "delete", path: "/runtime/v1/resources/{resourceId}"},
		{method: "get", path: "/runtime/v1/resources/{resourceId}/binding"},
		{method: "get", path: "/runtime/v1/operations/{operationId}"},
	}
	for _, endpoint := range operations {
		t.Run(endpoint.method+" "+endpoint.path, func(t *testing.T) {
			pathItem := objectAt(t, paths, endpoint.path)
			operation := objectAt(t, pathItem, endpoint.method)
			responses := objectAt(t, operation, "responses")
			if got := refAt(t, responses, "default"); got != "#/components/responses/RuntimeResourceError" {
				t.Fatalf("default response ref = %q", got)
			}
			if got := refAt(t, responses, "401"); got != "#/components/responses/Problem" {
				t.Fatalf("401 response ref = %q", got)
			}
		})
	}

	components := objectAt(t, document, "components")
	responseDefinitions := objectAt(t, components, "responses")
	problemResponse := objectAt(t, responseDefinitions, "Problem")
	if got := refAt(t, objectAt(t, objectAt(t, problemResponse, "content"), "application/problem+json"), "schema"); got != "#/components/schemas/Problem" {
		t.Fatalf("Problem response schema ref = %q", got)
	}
	runtimeErrorResponse := objectAt(t, responseDefinitions, "RuntimeResourceError")
	if got := refAt(t, objectAt(t, objectAt(t, runtimeErrorResponse, "content"), "application/json"), "schema"); got != "#/components/schemas/RuntimeResourceError" {
		t.Fatalf("RuntimeResourceError response schema ref = %q", got)
	}

	schemas := objectAt(t, components, "schemas")
	runtimeErrorSchema := objectAt(t, schemas, "RuntimeResourceError")
	if got := stringListAt(t, runtimeErrorSchema, "required"); !reflect.DeepEqual(got, []string{"code", "message"}) {
		t.Fatalf("RuntimeResourceError required = %#v", got)
	}
	errorProperties := objectAt(t, runtimeErrorSchema, "properties")
	code := objectAt(t, errorProperties, "code")
	if got := stringListAt(t, code, "enum"); !reflect.DeepEqual(got, []string{
		"bad_request", "forbidden", "not_found", "unprocessable", "internal_error",
	}) {
		t.Fatalf("RuntimeResourceError code enum = %#v", got)
	}
	if got := objectAt(t, errorProperties, "message")["type"]; got != "string" {
		t.Fatalf("RuntimeResourceError message type = %v", got)
	}

	problemSchema := objectAt(t, schemas, "Problem")
	operationSchema := objectAt(t, schemas, "Operation")
	if got := refAt(t, objectAt(t, operationSchema, "properties"), "error"); got != "#/components/schemas/Problem" {
		t.Fatalf("Operation.error schema ref = %q", got)
	}
	if got := stringListAt(t, problemSchema, "required"); !reflect.DeepEqual(got, []string{"type", "title", "status"}) {
		t.Fatalf("Problem required = %#v", got)
	}
	problemProperties := objectAt(t, problemSchema, "properties")
	if got := sortedKeys(problemProperties); !reflect.DeepEqual(got, []string{"detail", "instance", "status", "title", "type"}) {
		t.Fatalf("Problem properties = %#v", got)
	}
}

func objectAt(t *testing.T, object map[string]any, key string) map[string]any {
	t.Helper()
	value, ok := object[key].(map[string]any)
	if !ok {
		t.Fatalf("%q is %T, want object", key, object[key])
	}
	return value
}

func refAt(t *testing.T, object map[string]any, key string) string {
	t.Helper()
	value := objectAt(t, object, key)["$ref"]
	ref, ok := value.(string)
	if !ok {
		t.Fatalf("%q $ref is %T, want string", key, value)
	}
	return ref
}

func stringListAt(t *testing.T, object map[string]any, key string) []string {
	t.Helper()
	values, ok := object[key].([]any)
	if !ok {
		t.Fatalf("%q is %T, want list", key, object[key])
	}
	result := make([]string, len(values))
	for i, value := range values {
		item, ok := value.(string)
		if !ok {
			t.Fatalf("%q[%d] is %T, want string", key, i, value)
		}
		result[i] = item
	}
	return result
}

func sortedKeys(object map[string]any) []string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
