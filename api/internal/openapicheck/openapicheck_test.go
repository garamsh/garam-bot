package openapicheck_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/internal/openapicheck"
)

// recorder is a Reporter that keeps what it is told instead of failing the test.
type recorder struct {
	errors []string
	fatal  []string
}

func (r *recorder) Helper() {}
func (r *recorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}
func (r *recorder) Fatalf(format string, args ...any) {
	r.fatal = append(r.fatal, fmt.Sprintf(format, args...))
	panic(r)
}

type Inner struct {
	Count int64 `json:"count"`
}

type Outer struct {
	Name  string            `json:"name"`
	Mode  Mode              `json:"mode,omitempty"`
	Inner Inner             `json:"inner"`
	Any   json.RawMessage   `json:"any,omitempty"`
	Data  []byte            `json:"data"`
	List  []Inner           `json:"list,omitempty"`
	Map   map[string]string `json:"map,omitempty"`
	Skip  string            `json:"-"`
}

type Mode string

const sound = `
openapi: 3.1.0
paths:
  /a/{id}:
    get: { operationId: getA }
    put: { operationId: putA }
components:
  schemas:
    Inner:
      type: object
      required: [count]
      properties:
        count: { type: integer }
    Mode:
      type: string
      enum: [fast, slow]
    Outer:
      type: object
      required: [name, inner, data]
      properties:
        name: { type: string }
        mode: { $ref: "#/components/schemas/Mode" }
        inner: { $ref: "#/components/schemas/Inner" }
        any: {}
        data: { type: string, format: byte }
        list: { type: array, items: { $ref: "#/components/schemas/Inner" } }
        map: { type: object, additionalProperties: { type: string } }
`

// check runs every check the document is held to and returns what they found.
func check(t *testing.T, doc string) []string {
	t.Helper()
	r := &recorder{}
	c := openapicheck.Parse(r, []byte(doc))
	c.Struct("Outer", Outer{})
	c.Struct("Inner", Inner{})
	c.Enum("Mode", "fast", "slow")
	c.Operations("GET /a/{id}", "PUT /a/{id}")
	c.Done()
	require.Empty(t, r.fatal)
	return r.errors
}

func TestChecker_AcceptsADocumentThatMatchesItsTypes(t *testing.T) {
	assert.Empty(t, check(t, sound))
}

func TestChecker_FindsEachKindOfDrift(t *testing.T) {
	for _, tc := range []struct {
		name, from, to, want string
	}{
		{"a member the Go type does not have", "        map: {", "        extra: { type: string }\n        map: {", `has the member "extra" and the Go type does not`},
		{"a member the schema does not have", "        any: {}\n", "", `has the member "any" and the schema does not`},
		{"a member required in one and not the other", "required: [name, inner, data]", "required: [name, inner]", "required is"},
		{"another kind", "name: { type: string }", "name: { type: integer }", "Outer.name: the schema's type is integer"},
		{"a slice that is not an array", "list: { type: array,", "list: { type: object,", "Outer.list: the schema's type is object"},
		{"an element of another kind", "additionalProperties: { type: string }", "additionalProperties: { type: integer }", "Outer.map{}"},
		{"bytes without base64", "format: byte", "format: binary", "base64"},
		{"a typed member for any JSON", "any: {}", "any: { type: object }", "holds any JSON"},
		{"a reference to another type", `mode: { $ref: "#/components/schemas/Mode" }`, `mode: { $ref: "#/components/schemas/Inner" }`, "refers to Inner, and the Go type is Mode"},
		{"a reference to nothing", `inner: { $ref: "#/components/schemas/Inner" }`, `inner: { $ref: "#/components/schemas/Gone" }`, "Gone"},
		{"an enumeration value", "enum: [fast, slow]", "enum: [fast]", "enum is"},
		{"an operation the package does not name", "    put: { operationId: putA }", "    put: { operationId: putA }\n    delete: { operationId: delA }", "DELETE /a/{id}"},
		{"an operation the document lacks", "    put: { operationId: putA }\n", "", "PUT /a/{id}"},
		{"a shared operationId", "putA", "getA", "share the operationId getA"},
		{"a schema no type holds", "components:\n  schemas:\n", "components:\n  schemas:\n    Orphan: { type: object }\n", "Orphan is held to no Go type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Contains(t, sound, tc.from)
			found := check(t, strings.Replace(sound, tc.from, tc.to, 1))
			assert.True(t, anyContains(found, tc.want), "found %q, want one holding %q", found, tc.want)
		})
	}
}

func TestChecker_RefusesADocumentThatIsNotOpenAPI31(t *testing.T) {
	r := &recorder{}
	assert.Panics(t, func() { openapicheck.Parse(r, []byte("openapi: 3.0.3\n")) })
	assert.Contains(t, r.fatal[0], "not 3.1.0")
}

func anyContains(list []string, sub string) bool {
	for _, s := range list {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
