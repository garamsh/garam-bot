// Package openapicheck holds an interface's openapi.yaml to the Go types that state the same shapes.
//
// An interface's specification names its shapes twice: as Go types, which its clients and its
// reference servers compile against, and as an openapi.yaml, which an implementation in another
// language generates from. The two are written by hand, so they can disagree without a compiler to
// say so. A test of the interface's package loads the file and checks it against the types:
//
//	c := openapicheck.Load(t, "openapi.yaml")
//	c.Struct("Info", Info{})
//	c.Enum("Code", string(CodeInvalid), string(CodeUnauthorized))
//	c.Operations("GET "+PathPrefix+"info")
//	c.Done()
//
// What it compares is the members of an object (the JSON names, and which are required), the kind
// of each member, the values of an enumeration, and the method and path of each operation. What it
// does not compare is anything a Go type does not state: a status, a header, a bound or a pattern.
// README.md beside the file is normative for those.
package openapicheck

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"
)

// Reporter is where a check says what it found. *testing.T is one.
type Reporter interface {
	Helper()
	Errorf(format string, args ...any)
	Fatalf(format string, args ...any)
}

// Checker holds one openapi.yaml against the Go types given to it.
type Checker struct {
	r       Reporter
	root    map[string]any
	checked map[string]bool
	found   []string
}

// Load reads the file at path and fails r if it is not an OpenAPI 3.1 document.
func Load(r Reporter, path string) *Checker {
	r.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		r.Fatalf("%v", err)
	}
	return Parse(r, data)
}

// Parse is Load for a document already read.
func Parse(r Reporter, data []byte) *Checker {
	r.Helper()
	var root map[string]any
	if err := yaml.Unmarshal(data, &root); err != nil {
		r.Fatalf("the document is not YAML: %v", err)
	}
	if root["openapi"] != "3.1.0" {
		r.Fatalf("openapi is %v, not 3.1.0", root["openapi"])
	}
	return &Checker{r: r, root: root, checked: map[string]bool{}}
}

func (c *Checker) problem(format string, args ...any) {
	c.found = append(c.found, fmt.Sprintf(format, args...))
}

// Struct checks the schema name against the Go struct v: the same members, under their JSON names,
// required where the Go member is not omitempty, each of the kind its Go type has.
func (c *Checker) Struct(name string, v any) {
	c.checked[name] = true
	schema, ok := c.schema(name)
	if !ok {
		return
	}
	rt := reflect.TypeOf(v)
	if rt.Kind() != reflect.Struct {
		c.problem("%s: %s is not a struct", name, rt)
		return
	}
	if schema["type"] != "object" {
		c.problem("%s: type is %v, not object", name, schema["type"])
	}
	props, _ := schema["properties"].(map[string]any)
	fields := map[string]reflect.StructField{}
	var required []string
	for i := range rt.NumField() {
		f := rt.Field(i)
		tag := f.Tag.Get("json")
		if !f.IsExported() || tag == "-" {
			continue
		}
		member, opts, _ := strings.Cut(tag, ",")
		if member == "" {
			member = f.Name
		}
		fields[member] = f
		if !strings.Contains(","+opts+",", ",omitempty,") {
			required = append(required, member)
		}
	}
	for member := range fields {
		if _, ok := props[member]; !ok {
			c.problem("%s: the Go type has the member %q and the schema does not", name, member)
		}
	}
	for member, prop := range props {
		f, ok := fields[member]
		if !ok {
			c.problem("%s: the schema has the member %q and the Go type does not", name, member)
			continue
		}
		c.kind(name+"."+member, prop, f.Type)
	}
	var declared []string
	if list, ok := schema["required"].([]any); ok {
		for _, m := range list {
			declared = append(declared, fmt.Sprint(m))
		}
	}
	slices.Sort(required)
	slices.Sort(declared)
	if !slices.Equal(required, declared) {
		c.problem("%s: required is %v in the schema and %v in the Go type (members without omitempty)", name, declared, required)
	}
}

// Enum checks that the schema name is a string enumeration of exactly values.
func (c *Checker) Enum(name string, values ...string) {
	c.checked[name] = true
	schema, ok := c.schema(name)
	if !ok {
		return
	}
	if schema["type"] != "string" {
		c.problem("%s: type is %v, not string", name, schema["type"])
	}
	var declared []string
	list, _ := schema["enum"].([]any)
	for _, v := range list {
		declared = append(declared, fmt.Sprint(v))
	}
	want := slices.Clone(values)
	slices.Sort(want)
	slices.Sort(declared)
	if !slices.Equal(want, declared) {
		c.problem("%s: enum is %v in the schema and %v in the Go constants", name, declared, want)
	}
}

// Operations checks that the document has exactly the operations given, each as "METHOD /path", and
// that each names itself with an operationId no other has.
func (c *Checker) Operations(want ...string) {
	var have []string
	ids := map[string]string{}
	paths, _ := c.root["paths"].(map[string]any)
	for path, item := range paths {
		methods, _ := item.(map[string]any)
		for method, op := range methods {
			switch method {
			case "get", "put", "post", "delete", "patch", "head", "options", "trace":
			default:
				continue
			}
			key := strings.ToUpper(method) + " " + path
			have = append(have, key)
			id, _ := op.(map[string]any)["operationId"].(string)
			switch {
			case id == "":
				c.problem("%s has no operationId", key)
			case ids[id] != "":
				c.problem("%s and %s share the operationId %s", ids[id], key, id)
			default:
				ids[id] = key
			}
		}
	}
	want = slices.Clone(want)
	slices.Sort(want)
	slices.Sort(have)
	for _, w := range want {
		if !slices.Contains(have, w) {
			c.problem("the Go package names the operation %s and the document does not", w)
		}
	}
	for _, h := range have {
		if !slices.Contains(want, h) {
			c.problem("the document has the operation %s and the Go package does not name it", h)
		}
	}
}

// Done reports what the checks found. It also fails on a $ref that points nowhere and on a schema
// that no check named, which no Go type holds to anything.
func (c *Checker) Done() {
	c.r.Helper()
	c.refs(c.root)
	schemas, _ := c.components("schemas")
	for name := range schemas {
		if !c.checked[name] {
			c.problem("the schema %s is held to no Go type", name)
		}
	}
	slices.Sort(c.found)
	for _, p := range slices.Compact(c.found) {
		c.r.Errorf("%s", p)
	}
}

func (c *Checker) components(kind string) (map[string]any, bool) {
	comps, _ := c.root["components"].(map[string]any)
	m, ok := comps[kind].(map[string]any)
	return m, ok
}

func (c *Checker) schema(name string) (map[string]any, bool) {
	schemas, _ := c.components("schemas")
	s, ok := schemas[name].(map[string]any)
	if !ok {
		c.problem("%s: the schema is missing", name)
	}
	return s, ok
}

// kind checks the schema of one member against its Go type.
func (c *Checker) kind(where string, schema any, rt reflect.Type) {
	for rt.Kind() == reflect.Pointer {
		rt = rt.Elem()
	}
	s, _ := schema.(map[string]any)
	if ref, ok := s["$ref"].(string); ok {
		name := strings.TrimPrefix(ref, "#/components/schemas/")
		// A struct, or a string with constants of its own, is a schema of its own, named as the type is.
		if rt.Kind() == reflect.Struct || (rt.Kind() == reflect.String && rt.PkgPath() != "") {
			if name != rt.Name() {
				c.problem("%s: refers to %s, and the Go type is %s", where, name, rt.Name())
			}
		}
		target, ok := c.schema(name)
		if !ok || !strings.HasPrefix(ref, "#/components/schemas/") {
			return
		}
		s = target
	}
	if rt == reflect.TypeFor[json.RawMessage]() || rt.Kind() == reflect.Interface {
		if _, typed := s["type"]; typed {
			c.problem("%s: the Go type holds any JSON, and the schema says type %v", where, s["type"])
		}
		return
	}
	want := ""
	switch rt.Kind() {
	case reflect.String:
		want = "string"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		want = "integer"
	case reflect.Float32, reflect.Float64:
		want = "number"
	case reflect.Bool:
		want = "boolean"
	case reflect.Struct:
		want = "object"
	case reflect.Slice:
		if rt.Elem().Kind() == reflect.Uint8 {
			want = "string"
			if s["format"] != "byte" {
				c.problem("%s: the Go type is []byte, which JSON carries as base64, and the schema's format is %v, not byte", where, s["format"])
			}
		} else {
			want = "array"
			c.kind(where+"[]", s["items"], rt.Elem())
		}
	case reflect.Map:
		want = "object"
		if rt.Key().Kind() != reflect.String {
			c.problem("%s: the Go map is keyed by %s, and JSON keys are strings", where, rt.Key())
		}
		c.kind(where+"{}", s["additionalProperties"], rt.Elem())
	default:
		c.problem("%s: the Go type %s has no counterpart this check knows", where, rt)
		return
	}
	if s["type"] != want {
		c.problem("%s: the schema's type is %v, and the Go type %s is %s", where, s["type"], rt, want)
	}
}

// refs walks the document and fails every $ref that names nothing.
func (c *Checker) refs(node any) {
	switch n := node.(type) {
	case map[string]any:
		if ref, ok := n["$ref"].(string); ok && !c.resolves(ref) {
			c.problem("%s refers to nothing", ref)
		}
		for _, v := range n {
			c.refs(v)
		}
	case []any:
		for _, v := range n {
			c.refs(v)
		}
	}
}

func (c *Checker) resolves(ref string) bool {
	rest, ok := strings.CutPrefix(ref, "#/")
	if !ok {
		return false
	}
	var node any = c.root
	for _, part := range strings.Split(rest, "/") {
		m, ok := node.(map[string]any)
		if !ok {
			return false
		}
		if node, ok = m[part]; !ok {
			return false
		}
	}
	return true
}
