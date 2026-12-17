package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/KopiasCsaba/ai-command-gateway/examples"
	"github.com/KopiasCsaba/ai-command-gateway/internal/gw"

	"go.yaml.in/yaml/v3"
)

func loadSchema(t *testing.T, name string) map[string]any {
	t.Helper()
	data, err := examples.Files.ReadFile("schemas/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return doc
}

// definition returns the schema object at a "$defs" name ("" is the root).
func definition(doc map[string]any, name string) map[string]any {
	if name == "" {
		return doc
	}
	return doc["$defs"].(map[string]any)[name].(map[string]any)
}

func yamlKeys(typ reflect.Type) []string {
	var keys []string
	for f := range typ.Fields() {
		if key := f.Tag.Get("yaml"); key != "" && key != "-" {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// The schemas describe exactly the keys the Go types read.
func TestSchemaKeysMatchTypes(t *testing.T) {
	config, app := loadSchema(t, "config.schema.json"), loadSchema(t, "app.schema.json")
	for _, c := range []struct {
		doc  map[string]any
		def  string
		typ  reflect.Type
		name string
	}{
		{config, "", reflect.TypeFor[gw.Config](), "config"},
		{config, "client", reflect.TypeFor[gw.Client](), "client"},
		{app, "", reflect.TypeFor[gw.App](), "app"},
		{app, "param", reflect.TypeFor[gw.Param](), "param"},
		{app, "test", reflect.TypeFor[gw.Test](), "test"},
	} {
		def := definition(c.doc, c.def)
		props, _ := def["properties"].(map[string]any)
		got := slices.Sorted(maps.Keys(props))
		if want := yamlKeys(c.typ); !slices.Equal(got, want) {
			t.Errorf("%s: schema has %v, Go type has %v", c.name, got, want)
		}
		if def["additionalProperties"] != false {
			t.Errorf("%s: additionalProperties must be false", c.name)
		}
		for key, p := range props {
			if d, _ := p.(map[string]any)["description"].(string); d == "" && p.(map[string]any)["$ref"] == nil {
				t.Errorf("%s.%s has no description", c.name, key)
			}
		}
	}
}

// check validates a decoded YAML value against the subset of JSON Schema the
// shipped schemas use for structure: $ref, type, enum, required, properties,
// additionalProperties and items. Patterns and ranges are the loader's job.
func check(root, schema map[string]any, v any, where string) []string {
	if ref, ok := schema["$ref"].(string); ok {
		return check(root, definition(root, strings.TrimPrefix(ref, "#/$defs/")), v, where)
	}
	var bad []string
	if types, ok := schema["type"]; ok {
		list, _ := types.([]any)
		if s, ok := types.(string); ok {
			list = []any{s}
		}
		if !slices.ContainsFunc(list, func(typ any) bool { return isType(typ.(string), v) }) {
			return []string{fmt.Sprintf("%s: %v is not %v", where, v, types)}
		}
	}
	if enum, ok := schema["enum"].([]any); ok && !slices.Contains(enum, v) {
		bad = append(bad, fmt.Sprintf("%s: %v not in %v", where, v, enum))
	}
	switch v := v.(type) {
	case map[string]any:
		props, _ := schema["properties"].(map[string]any)
		for _, req := range anyStrings(schema["required"]) {
			if _, ok := v[req]; !ok {
				bad = append(bad, where+": missing "+req)
			}
		}
		for _, key := range slices.Sorted(maps.Keys(v)) {
			sub, known := props[key].(map[string]any)
			if !known {
				switch extra := schema["additionalProperties"].(type) {
				case map[string]any:
					sub = extra
				default:
					bad = append(bad, where+": unknown key "+key)
					continue
				}
			}
			bad = append(bad, check(root, sub, v[key], where+"."+key)...)
		}
	case []any:
		if items, ok := schema["items"].(map[string]any); ok {
			for i, item := range v {
				bad = append(bad, check(root, items, item, fmt.Sprintf("%s[%d]", where, i))...)
			}
		}
	}
	return bad
}

func anyStrings(v any) []string {
	var out []string
	list, _ := v.([]any)
	for _, s := range list {
		out = append(out, s.(string))
	}
	return out
}

func isType(typ string, v any) bool {
	switch typ {
	case "string":
		_, ok := v.(string)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "integer":
		_, ok := v.(int)
		return ok
	case "number":
		switch v.(type) {
		case int, float64:
			return true
		}
	case "array":
		_, ok := v.([]any)
		return ok
	case "object":
		_, ok := v.(map[string]any)
		return ok
	}
	return false
}

// Every shipped YAML file names its schema in the first line and conforms to it.
func TestExamplesMatchSchemas(t *testing.T) {
	schemas := map[string]map[string]any{}
	checked := 0
	err := fs.WalkDir(examples.Files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(name, ".yml") {
			return err
		}
		data, err := examples.Files.ReadFile(name)
		if err != nil {
			return err
		}
		first, _, _ := strings.Cut(string(data), "\n")
		ref, ok := strings.CutPrefix(first, "# yaml-language-server: $schema=")
		if !ok {
			t.Errorf("%s: first line must be the yaml-language-server schema header", name)
			return nil
		}
		target := path.Join(path.Dir(name), ref)
		if _, err := fs.Stat(examples.Files, target); err != nil {
			t.Errorf("%s: schema %s does not resolve: %v", name, ref, err)
			return nil
		}
		if want := "schemas/app.schema.json"; path.Dir(name) == "apps.d" && target != want || name == "config.yml" && target != "schemas/config.schema.json" {
			t.Errorf("%s: wrong schema %s", name, target)
		}
		if schemas[target] == nil {
			schemas[target] = loadSchema(t, path.Base(target))
		}
		var doc map[string]any
		if err := yaml.Unmarshal(data, &doc); err != nil {
			t.Errorf("%s: %v", name, err)
			return nil
		}
		for _, problem := range check(schemas[target], schemas[target], doc, name) {
			t.Error(problem)
		}
		checked++
		return nil
	})
	if err != nil || checked == 0 {
		t.Fatal(err, checked)
	}
}
