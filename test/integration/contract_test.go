//go:build integration

package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"go.yaml.in/yaml/v3"
)

const specURL = "mem:///eventforge.json"

// contract validates live traffic against openapi/eventforge.yaml. Every
// response the suite receives goes through it, so the document cannot drift.
type contract struct {
	doc      map[string]any
	compiler *jsonschema.Compiler
	ops      []operation

	mu      sync.Mutex
	schemas map[string]*jsonschema.Schema
	seen    map[string]map[int]bool // operation ID -> statuses observed
}

type operation struct {
	id, method, template string
	path                 *regexp.Regexp
	responses            map[string]any
}

var spec = sync.OnceValue(func() *contract {
	raw, err := os.ReadFile("../../openapi/eventforge.yaml")
	if err != nil {
		panic(err)
	}
	var v any
	if err := yaml.Unmarshal(raw, &v); err != nil {
		panic(err)
	}
	// Round-trip through JSON to obtain the number types the validator expects.
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		panic(err)
	}
	c := &contract{doc: doc.(map[string]any), compiler: jsonschema.NewCompiler(), schemas: map[string]*jsonschema.Schema{}, seen: map[string]map[int]bool{}}
	c.compiler.DefaultDraft(jsonschema.Draft2020)
	c.compiler.AssertFormat()
	if err := c.compiler.AddResource(specURL, doc); err != nil {
		panic(err)
	}
	param := regexp.MustCompile(`\\\{[^}]+\\\}`)
	for template, item := range c.doc["paths"].(map[string]any) {
		for method, op := range item.(map[string]any) {
			m, ok := op.(map[string]any)
			if !ok || m["operationId"] == nil {
				continue
			}
			c.ops = append(c.ops, operation{
				id: m["operationId"].(string), method: strings.ToUpper(method), template: template,
				path:      regexp.MustCompile("^" + param.ReplaceAllString(regexp.QuoteMeta(template), `[^/]+`) + "$"),
				responses: m["responses"].(map[string]any),
			})
		}
	}
	return c
})

func pointer(parts ...string) string {
	esc := strings.NewReplacer("~", "~0", "/", "~1", "{", "%7B", "}", "%7D")
	for i, p := range parts {
		parts[i] = esc.Replace(p)
	}
	return "#/" + strings.Join(parts, "/")
}

// check fails the test when a response is undocumented or malformed.
func (c *contract) check(t testing.TB, method, path string, status int, header http.Header, body []byte) {
	t.Helper()
	var op *operation
	for i := range c.ops {
		if c.ops[i].method == method && c.ops[i].path.MatchString(path) {
			op = &c.ops[i]
		}
	}
	if op == nil {
		if status != http.StatusNotFound && status != http.StatusMethodNotAllowed {
			t.Errorf("contract: undocumented operation %s %s answered %d", method, path, status)
		}
		return
	}
	code := strconv.Itoa(status)
	resp, ok := op.responses[code].(map[string]any)
	if !ok {
		t.Errorf("contract: %s answered an undocumented %d: %s", op.id, status, body)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen[op.id] == nil {
		c.seen[op.id] = map[int]bool{}
	}
	c.seen[op.id][status] = true

	at := pointer("paths", op.template, strings.ToLower(method), "responses", code)
	if ref, ok := resp["$ref"].(string); ok {
		at = ref
		resp = c.doc["components"].(map[string]any)["responses"].(map[string]any)[ref[strings.LastIndex(ref, "/")+1:]].(map[string]any)
	}
	if headers, ok := resp["headers"].(map[string]any); ok {
		for name := range headers {
			if header.Get(name) == "" {
				t.Errorf("contract: %s %d lacks the %s header", op.id, status, name)
			}
		}
	}
	if resp["content"] == nil {
		if len(body) != 0 {
			t.Errorf("contract: %s %d must have no body, got %s", op.id, status, body)
		}
		return
	}
	if ct := header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("contract: %s %d has content type %q", op.id, status, ct)
	}
	loc := specURL + at + "/content/application~1json/schema"
	schema := c.schemas[loc]
	if schema == nil {
		var err error
		if schema, err = c.compiler.Compile(loc); err != nil {
			t.Fatalf("contract: compile %s: %v", loc, err)
		}
		c.schemas[loc] = schema
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err == nil {
		err = schema.Validate(v)
	}
	if err != nil {
		t.Errorf("contract: %s %d does not match the document: %v\n%s", op.id, status, err, body)
	}
}

// uncovered lists operations for which no successful response was validated.
func (c *contract) uncovered() (out []string) {
	for _, op := range c.ops {
		ok := false
		for status := range c.seen[op.id] {
			ok = ok || status < 300
		}
		if !ok {
			out = append(out, op.id)
		}
	}
	sort.Strings(out)
	return out
}

func TestEveryRouteIsDocumented(t *testing.T) {
	e := newEnv(t)
	routes, documented := map[string]bool{}, map[string]bool{}
	names := regexp.MustCompile(`\{[^}]+\}`)
	err := chi.Walk(e.handler.(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		routes[method+" "+names.ReplaceAllString(strings.TrimSuffix(route, "/"), "{}")] = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range spec().ops {
		documented[op.method+" "+names.ReplaceAllString(op.template, "{}")] = true
	}
	for r := range routes {
		if !documented[r] {
			t.Errorf("route missing from the document: %s", r)
		}
	}
	for d := range documented {
		if !routes[d] {
			t.Errorf("documented operation is not implemented: %s", d)
		}
	}
	if len(routes) < 25 {
		t.Errorf("only %d routes found; the walk is broken", len(routes))
	}
}

// TestMain verifies, once everything ran, that the whole API was exercised.
func TestMain(m *testing.M) {
	code := m.Run()
	filter := ""
	for _, a := range os.Args {
		if strings.HasPrefix(a, "-test.run=") {
			filter = a
		}
	}
	if code == 0 && filter == "" {
		if missing := spec().uncovered(); len(missing) > 0 {
			fmt.Println("contract: no successful response was validated for:", strings.Join(missing, ", "))
			code = 1
		} else {
			fmt.Printf("contract: successful responses of all %d operations validated\n", len(spec().ops))
		}
	}
	dropTemplate()
	os.Exit(code)
}
