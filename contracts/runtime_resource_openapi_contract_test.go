package contracts_test

import (
	"reflect"
	"sort"
	"strings"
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

// TestRuntimeCapabilitiesPaginationOpenAPIContract proves the normative
// capabilities list contract carries the bounded pagination shape of
// docs/spec/runtime-list-pagination-v1.md: the `page`/`page_size` query
// parameters, the `pagination` envelope as a required sibling of the
// `capabilities` collection and the shared `Pagination` schema bounds.
func TestRuntimeCapabilitiesPaginationOpenAPIContract(t *testing.T) {
	var document map[string]any
	if err := yaml.Unmarshal(runtimeapiv1.OpenAPI, &document); err != nil {
		t.Fatalf("parse embedded Runtime API OpenAPI: %v", err)
	}

	operation := objectAt(t, objectAt(t, objectAt(t, document, "paths"), "/runtime/v1/capabilities"), "get")
	parameterNames := make([]string, 0, 2)
	for _, parameter := range operation["parameters"].([]any) {
		reference, ok := parameter.(map[string]any)
		if !ok {
			t.Fatalf("capability list parameter is %T, want object", parameter)
		}
		ref, ok := reference["$ref"].(string)
		if !ok {
			t.Fatalf("capability list parameter $ref is %T, want string", reference["$ref"])
		}
		parameterNames = append(parameterNames, strings.TrimPrefix(ref, "#/components/parameters/"))
	}
	if !reflect.DeepEqual(parameterNames, []string{"Page", "PageSize"}) {
		t.Fatalf("capability list parameters = %#v", parameterNames)
	}
	parameters := objectAt(t, objectAt(t, document, "components"), "parameters")
	page := objectAt(t, parameters, "Page")
	if got := page["name"]; got != "page" {
		t.Fatalf("Page parameter name = %v", got)
	}
	if got := page["in"]; got != "query" {
		t.Fatalf("Page parameter location = %v", got)
	}
	if got := intAt(t, objectAt(t, page, "schema"), "minimum"); got != 1 {
		t.Fatalf("Page minimum = %v", got)
	}
	pageSize := objectAt(t, parameters, "PageSize")
	if got := pageSize["name"]; got != "page_size" {
		t.Fatalf("PageSize parameter name = %v", got)
	}
	if got := pageSize["in"]; got != "query" {
		t.Fatalf("PageSize parameter location = %v", got)
	}
	if got := intAt(t, objectAt(t, pageSize, "schema"), "maximum"); got != 100 {
		t.Fatalf("PageSize maximum = %v", got)
	}

	listSchema := objectAt(t, objectAt(t, objectAt(t, document, "components"), "schemas"), "CapabilityListResponse")
	if got := stringListAt(t, listSchema, "required"); !reflect.DeepEqual(got, []string{"capabilities", "pagination"}) {
		t.Fatalf("CapabilityListResponse required = %#v", got)
	}
	if got := refAt(t, objectAt(t, listSchema, "properties"), "pagination"); got != "#/components/schemas/Pagination" {
		t.Fatalf("CapabilityListResponse pagination ref = %q", got)
	}
	capabilities := objectAt(t, objectAt(t, listSchema, "properties"), "capabilities")
	if got := capabilities["type"]; got != "array" {
		t.Fatalf("CapabilityListResponse capabilities type = %v", got)
	}
	if got := refAt(t, capabilities, "items"); got != "#/components/schemas/Capability" {
		t.Fatalf("CapabilityListResponse capabilities items ref = %q", got)
	}

	pagination := objectAt(t, objectAt(t, objectAt(t, document, "components"), "schemas"), "Pagination")
	if got := stringListAt(t, pagination, "required"); !reflect.DeepEqual(got, []string{"page", "page_size", "total", "total_pages", "next_page"}) {
		t.Fatalf("Pagination required = %#v", got)
	}
	properties := objectAt(t, pagination, "properties")
	if got := sortedKeys(properties); !reflect.DeepEqual(got, []string{"next_page", "page", "page_size", "total", "total_pages"}) {
		t.Fatalf("Pagination properties = %#v", got)
	}
	if got := intAt(t, objectAt(t, properties, "total_pages"), "minimum"); got != 1 {
		t.Fatalf("Pagination total_pages minimum = %v", got)
	}
	if got := stringListAt(t, objectAt(t, properties, "next_page"), "type"); !reflect.DeepEqual(got, []string{"integer", "null"}) {
		t.Fatalf("Pagination next_page type = %#v", got)
	}
}

// intAt reads an integer-valued JSON number without depending on whether the
// YAML parser decodes it as int or float64.
func intAt(t *testing.T, object map[string]any, key string) int {
	t.Helper()
	switch value := object[key].(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	default:
		t.Fatalf("%q is %T, want an integer", key, object[key])
		return 0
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
