package gw

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func paramApp(params map[string]Param) *App {
	return &App{Description: "Demo", Exec: "/private/program", Args: []string{"private-arg"}, Params: params}
}

func TestInvocation(t *testing.T) {
	var a App
	err := yaml.Unmarshal([]byte(`
description: Demo
exec: /private/program
args: ['fixed arg', '', '$HOME']
env: {HOST_SETTING: fixed}
params:
  arg: {type: string, positional: true, required: true}
  verbose: {type: bool, flag: -v, default: true}
  times: {type: int, min: 0, max: 9223372036854775807, default: 0, flag: -n}
  ratio: {type: float, min: -2, max: 1.5, default: 1, flag: --ratio}
  mode: {type: enum, choices: [slow, fast], flag: --mode}
  debug: {type: bool, env: DEBUG_SETTING, default: false}
  code:
    type: regexp
    pattern: 'a|ab'
    env: PRODUCT_CODE
    description: Optional code
`), &a)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateApp(&a); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		raw  string
		args []string
		env  map[string]string
	}{
		{` {"arg":""} `, []string{"--ratio", "1", "-n", "0", "-v", ""}, map[string]string{"DEBUG_SETTING": "false"}},
		{`{"times":9223372036854775807,"verbose":false,"arg":"a b;$(pwd) '$x'\n", "mode":"fast", "code":"ab", "debug":true,"ratio":15e-1}`,
			[]string{"--mode", "fast", "--ratio", "1.5", "-n", "9223372036854775807", "a b;$(pwd) '$x'\n"}, map[string]string{"DEBUG_SETTING": "true", "PRODUCT_CODE": "ab"}},
	}
	for _, tc := range cases {
		tc.env["HOST_SETTING"] = "fixed"
		want := Invocation{Argv: append([]string{a.Exec, "fixed arg", "", "$HOME"}, tc.args...), Env: tc.env}
		for range 5 {
			inv, err := buildJSON(&a, []byte(tc.raw))
			if err != nil || !reflect.DeepEqual(inv, want) {
				t.Fatalf("got %#v, %v; want %#v", inv, err, want)
			}
			inv.Argv[1] = "mutated"
			inv.Env["HOST_SETTING"] = "mutated"
		}
	}
	data, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	for _, hidden := range []string{"private", "HOST_SETTING", "DEBUG_SETTING", "PRODUCT_CODE", "--ratio", "positional"} {
		if strings.Contains(string(data), hidden) {
			t.Fatalf("disclosed %s", hidden)
		}
	}
	for _, public := range []string{`"default":false`, `"default":0`, `"choices":["slow","fast"]`, `"pattern":"a|ab"`, `"description":"Optional code"`} {
		if !strings.Contains(string(data), public) {
			t.Fatalf("missing %s", public)
		}
	}
}

func TestDecimalArguments(t *testing.T) {
	p := Param{Type: "float"}
	for input, want := range map[string]string{
		"10000000": "10000000", "1.0": "1", "1.25e2": "125", "0.5": "0.5", "0.00001": "0.00001", "1e16": "10000000000000000",
	} {
		if got, ok := p.format(json.Number(input)); !ok || got != want {
			t.Errorf("%s: got %q, valid=%v; want %q", input, got, ok, want)
		}
	}
}

func TestBadParam(t *testing.T) {
	for _, fields := range []string{`type: misspelled, env: A`, `type: regexp, env: A, pattern: '('`} {
		var p Param
		if err := yaml.Unmarshal([]byte("{"+fields+"}"), &p); err != nil {
			t.Fatalf("bad test data %s: %v", fields, err)
		}
		if err := validateApp(paramApp(map[string]Param{"x": p})); err == nil {
			t.Errorf("accepted %s", fields)
		}
	}
}

func TestParamRouting(t *testing.T) {
	bad := []map[string]Param{
		{"x": {Type: "string"}},                                                         // routed nowhere
		{"x": {Type: "string", Flag: "-x", Env: "X"}},                                   // two routes
		{"x": {Type: "string", Positional: true, Env: "X"}},                             // two routes
		{"x": {Type: "string", Env: "1X"}},                                              // bad env name
		{"x": {Type: "string", Env: "A=B"}},                                             // bad env name
		{"x": {Type: "string", Positional: true}, "y": {Type: "int", Positional: true}}, // two positionals
	}
	for _, params := range bad {
		if err := validateApp(paramApp(params)); err == nil {
			t.Errorf("accepted %+v", params)
		}
	}
	good := map[string]Param{"x": {Type: "string", Positional: true}, "y": {Type: "int", Env: "_Y1"}, "z": {Type: "bool", Flag: "-z"}}
	if err := validateApp(paramApp(good)); err != nil {
		t.Errorf("rejected valid routing: %v", err)
	}
}

func TestBadRequest(t *testing.T) {
	a := paramApp(map[string]Param{
		"s": {Type: "string", Flag: "--private-flag", MinLength: new(1), MaxLength: new(30)},
		"i": {Type: "int", Env: "PRIVATE_INT", Min: int64(-2), Max: int64(9007199254740992)},
		"f": {Type: "float", Env: "PRIVATE_FLOAT", Min: -1.5, Max: 2},
		"b": {Type: "bool", Env: "PRIVATE_BOOL"}, "e": {Type: "enum", Choices: []string{"x"}, Env: "PRIVATE_ENUM"},
		"r": {Type: "regexp", Pattern: `[a-z]+`, Env: "PRIVATE_CODE"},
	})
	if err := validateApp(a); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		``, `[]`, `null`, `false`, `42`, `"secret"`, `{`, `{1:1}`, `{"s"`, `{"s":"secret",}`,
		`{} []`, `{}secret`, `{"s":null}`, `{"s":{}}`, `{"s":[]}`, `{"secret":"secret"}`, `{"S":"secret"}`,
		`{"s":true}`, `{"s":0}`,
		`{"s":""}`, `{"s":"--option"}`, `{"s":"secret\u0000"}`,
		"{\"s\":\"\xff\"}", `{"s":"1234567890123456789012345678901"}`, `{"r":"x1"}`, `{"r":"1x"}`, `{"r":"a\n"}`,
		`{"e":"secret"}`, `{"e":1}`, `{"i":-3}`, `{"i":1.0}`, `{"i":1e0}`, `{"i":"1"}`, `{"i":true}`,
		`{"i":9223372036854775808}`, `{"i":9007199254740993}`, `{"f":-1.6}`, `{"f":2.01}`, `{"f":1e400}`,
		`{"f":"1"}`, `{"f":NaN}`, `{"b":"true"}`, `{"b":0}`,
	} {
		inv, err := buildJSON(a, []byte(raw))
		if err == nil || inv.Argv != nil || inv.Env != nil {
			t.Errorf("accepted or returned partial invocation for %q", raw)
			continue
		}
		if strings.Contains(strings.ToLower(err.Error()), "private") || strings.Contains(err.Error(), "secret") {
			t.Errorf("error leaked values: %s", err)
		}
	}
}

func TestInvocationBoundaries(t *testing.T) {
	a := paramApp(map[string]Param{
		"text": {Type: "string", Env: "VALUE", MinLength: new(2), MaxLength: new(2), Required: true},
		"int":  {Type: "int", Env: "COUNT", Min: int64(math.MinInt64)},
		"bool": {Type: "bool", Positional: true},
	})
	if err := validateApp(a); err != nil {
		t.Fatal(err)
	}
	if _, err := buildJSON(a, []byte(`{}`)); err == nil {
		t.Error("accepted missing required text")
	}
	inv, err := buildJSON(a, []byte(`{"text":"-𝄞", "int":-9223372036854775808,"bool":false}`))
	want := Invocation{Argv: []string{a.Exec, a.Args[0], "false"}, Env: map[string]string{"VALUE": "-𝄞", "COUNT": "-9223372036854775808"}}
	if err != nil || !reflect.DeepEqual(inv, want) {
		t.Fatalf("got %#v, %v; want %#v", inv, err, want)
	}
}

func FuzzBuildInvocation(f *testing.F) {
	a := paramApp(map[string]Param{"x": {Type: "string", Positional: true, Required: true}})
	if err := validateApp(a); err != nil {
		f.Fatal(err)
	}
	for _, seed := range []string{`{"x":"test $HOME"}`, `{"x":"\\ud800"}`, `{"x":"𝄞"}`, `{"x":"\u0000"}`, `{"x":null}`, `{"x":"a","x":"b"}`, `{}`} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		inv, err := buildJSON(a, raw)
		if err != nil {
			return
		}
		var input map[string]string
		if json.Unmarshal(raw, &input) != nil || len(input) != 1 {
			t.Fatalf("unexpected success %q", raw)
		}
		s, ok := input["x"]
		if !ok || strings.ContainsRune(s, 0) || strings.HasPrefix(s, "-") || !reflect.DeepEqual(inv.Argv, []string{a.Exec, a.Args[0], s}) || inv.Env != nil {
			t.Fatalf("boundary violation for %q: %#v", raw, inv)
		}
	})
}

func TestDefaultStringLength(t *testing.T) {
	a := paramApp(map[string]Param{"s": {Type: "string", Flag: "--s"}, "t": {Type: "string", Flag: "--t", MaxLength: new(5)}})
	if err := validateApp(a); err != nil {
		t.Fatal(err)
	}
	if got := *a.Params["s"].MaxLength; got != defaultMaxLength {
		t.Fatalf("default max_length = %d", got)
	}
	if _, err := buildJSON(a, []byte(`{"s":"`+strings.Repeat("x", defaultMaxLength)+`"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := buildJSON(a, []byte(`{"s":"`+strings.Repeat("x", defaultMaxLength+1)+`"}`)); err == nil {
		t.Fatal("oversized string accepted")
	}
	if *a.Params["t"].MaxLength != 5 {
		t.Fatal("explicit max_length changed")
	}
}

func TestParseRunRequest(t *testing.T) {
	req, err := ParseRunRequest([]byte(`{"params": {"a": 1, "b":"x"}, "caller": {"starter":"s","pid":3,"description":"d"}}`))
	if err != nil || len(req.Params) != 2 || string(req.Params["b"]) != `"x"` || *req.Caller != (Caller{"s", 3, "d"}) {
		t.Fatalf("%+v %v", req, err)
	}
	if req, err = ParseRunRequest([]byte(`{}`)); err != nil || req.Caller != nil || len(req.Params) != 0 {
		t.Fatal(req, err)
	}
	for _, bad := range []string{``, `null`, `[]`, `{"a":1}`, `{"caller":{"x":1}}`, `{"params":[]}`, `{} {}`, `{}x`, "{\"params\":{\"a\":\"\xff\"}}"} {
		if _, err := ParseRunRequest([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	a := paramApp(map[string]Param{"caller": {Type: "string", Flag: "--caller"}})
	if err := validateApp(a); err != nil {
		t.Fatal(err)
	}
	req, err = ParseRunRequest([]byte(`{"params": {"caller": "me"}}`))
	if inv, err2 := BuildInvocation(a, req.Params); err != nil || err2 != nil || inv.Argv[len(inv.Argv)-1] != "me" {
		t.Fatal(inv, err, err2)
	}
}

func TestNegativePositionalNumbers(t *testing.T) {
	for _, typ := range []string{"int", "float"} {
		for _, tt := range []struct {
			name string
			p    Param
			ok   bool
		}{
			{"positional", Param{Positional: true}, false},
			{"positional allow_dash", Param{Positional: true, AllowDash: true}, true},
			{"flag", Param{Flag: "-n"}, true},
			{"env", Param{Env: "N"}, true},
		} {
			t.Run(typ+" "+tt.name, func(t *testing.T) {
				tt.p.Type = typ
				a := paramApp(map[string]Param{"n": tt.p})
				if err := validateApp(a); err != nil {
					t.Fatal(err)
				}
				_, err := buildJSON(a, []byte(`{"n":-5}`))
				if (err == nil) != tt.ok {
					t.Fatalf("err = %v, want ok=%v", err, tt.ok)
				}
				if _, err := buildJSON(a, []byte(`{"n":5}`)); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}
