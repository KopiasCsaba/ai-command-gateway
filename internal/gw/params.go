package gw

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Default and the numeric bounds retain their YAML scalar types: in particular,
// an int limit must not get rounded to the nearest float64.
type Param struct {
	Type        string   `yaml:"type" json:"type"`
	Description string   `yaml:"description" json:"description,omitempty"`
	Required    bool     `yaml:"required" json:"required,omitempty"`
	Default     any      `yaml:"default" json:"default,omitempty"`
	Min         any      `yaml:"min" json:"min,omitempty"`
	Max         any      `yaml:"max" json:"max,omitempty"`
	MinLength   *int     `yaml:"min_length" json:"min_length,omitempty"`
	MaxLength   *int     `yaml:"max_length" json:"max_length,omitempty"`
	Choices     []string `yaml:"choices" json:"choices,omitempty"`
	Pattern     string   `yaml:"pattern" json:"pattern,omitempty"`
	Flag        string   `yaml:"flag" json:"-"`
	Positional  bool     `yaml:"positional" json:"-"`
	AllowDash   bool     `yaml:"allow_dash" json:"allow_dash,omitempty"`
	Env         string   `yaml:"env" json:"-"`

	re *regexp.Regexp
}

// defaultMaxLength bounds string parameters that declare no max_length.
const defaultMaxLength = 4096

// validateApp compiles the parameters once, before the app is published. It
// checks what the gateway itself relies on (types, patterns, defaults for
// strings) and that every value has exactly one destination: a flag, an
// environment variable, or the app's single positional argument.
func validateApp(a *App) error {
	var positional []string
	for name, p := range a.Params {
		if err := p.validate(); err != nil {
			return fmt.Errorf("parameter %s: %w", name, err)
		}
		if p.Positional {
			positional = append(positional, name)
		}
		a.Params[name] = p
	}
	if len(positional) > 1 {
		slices.Sort(positional)
		return fmt.Errorf("parameters %s: at most one may be positional", strings.Join(positional, ", "))
	}
	return nil
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// route checks that the parameter goes to exactly one place.
func (p *Param) route() error {
	routes := 0
	for _, set := range []bool{p.Flag != "", p.Env != "", p.Positional} {
		if set {
			routes++
		}
	}
	if routes != 1 {
		return errors.New("needs exactly one of flag, env or positional")
	}
	if p.Env != "" && !envName.MatchString(p.Env) {
		return fmt.Errorf("invalid env name %q", p.Env)
	}
	return nil
}

func (p *Param) validate() error {
	if err := p.route(); err != nil {
		return err
	}
	switch p.Type {
	case "int", "float", "bool", "enum":
	case "string":
		if p.MaxLength == nil {
			limit := max(defaultMaxLength, derefInt(p.MinLength))
			p.MaxLength = &limit
		}
	case "regexp":
		re, err := regexp.Compile(p.Pattern)
		if err != nil {
			return fmt.Errorf("invalid pattern: %w", err)
		}
		re.Longest() // a|ab must accept ab when checking for a complete match.
		p.re = re
	default:
		return errors.New("unsupported type")
	}
	return nil
}

func derefInt(n *int) int {
	if n == nil {
		return 0
	}
	return *n
}

func integer(x any) (int64, bool) {
	switch n := x.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case json.Number:
		v, err := n.Int64()
		return v, err == nil
	}
	return 0, false
}

func decimal(x any) (float64, bool) {
	switch n := x.(type) {
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case json.Number:
		v, err := n.Float64()
		return v, err == nil
	default:
		v, ok := integer(n)
		return float64(v), ok
	}
}

func bounded[T int64 | float64](p Param, x any, parse func(any) (T, bool)) (T, bool) {
	v, ok := parse(x)
	min, minOK := parse(p.Min)
	max, maxOK := parse(p.Max)
	return v, ok && (p.Min == nil || minOK && v >= min) && (p.Max == nil || maxOK && v <= max)
}

func (p Param) validString(s string) bool {
	// Never let free-form text become a new option in the target parser.
	if !validText(s) || !p.AllowDash && p.Env == "" && strings.HasPrefix(s, "-") {
		return false
	}
	n := utf8.RuneCountInString(s)
	return (p.MinLength == nil || n >= *p.MinLength) && (p.MaxLength == nil || n <= *p.MaxLength)
}

// numeric rejects a negative number in a positional argument, where the target
// parser would take it for an option. A flag's value is its own argument and
// is consumed by the flag, so negatives stay possible there.
func (p Param) numeric(s string, ok bool) (string, bool) {
	return s, ok && (!p.Positional || p.AllowDash || !strings.HasPrefix(s, "-"))
}

// format is shared between startup validation and requests. No coercion of
// strings to numbers or booleans, and no shell quoting or expansion.
func (p Param) format(x any) (string, bool) {
	switch p.Type {
	case "int":
		n, ok := bounded(p, x, integer)
		return p.numeric(strconv.FormatInt(n, 10), ok)
	case "float":
		n, ok := bounded(p, x, decimal)
		return p.numeric(strconv.FormatFloat(n, 'f', -1, 64), ok)
	case "bool":
		b, ok := x.(bool)
		return strconv.FormatBool(b), ok
	case "string", "enum", "regexp":
		s, ok := x.(string)
		if !ok || !p.validString(s) {
			return "", false
		}
		switch p.Type {
		case "enum":
			return s, slices.Contains(p.Choices, s)
		case "regexp":
			match := p.re.FindStringIndex(s)
			return s, match != nil && match[0] == 0 && match[1] == len(s)
		}
		return s, true
	}
	return "", false
}

var errParams = errors.New("expected a JSON object of string, number or boolean parameters")

// ParseParams decodes a JSON object of parameters. Invalid UTF-8 is refused outright, since
// encoding/json would silently repair it.
func ParseParams(raw []byte) (map[string]json.RawMessage, error) {
	var obj map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(raw))
	if !utf8.Valid(raw) || dec.Decode(&obj) != nil || obj == nil {
		return nil, errParams
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errParams
	}
	return obj, nil
}

// RunRequest is the body of a run request: parameters and an optional caller.
type RunRequest struct {
	Params map[string]json.RawMessage `json:"params"`
	Caller *Caller                    `json:"caller"`
}

// ParseRunRequest decodes a run request, refusing unknown fields, invalid
// UTF-8 and trailing data.
func ParseRunRequest(raw []byte) (RunRequest, error) {
	var req RunRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if !utf8.Valid(raw) || !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) || dec.Decode(&req) != nil {
		return RunRequest{}, errors.New(`expected a JSON object like {"params": {...}, "caller": {...}}`)
	}
	if _, err := dec.Token(); err != io.EOF {
		return RunRequest{}, errors.New("unexpected data after the JSON object")
	}
	return req, nil
}

// scalar decodes one parameter value: a string, a number (as json.Number) or a boolean.
func scalar(raw json.RawMessage) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, errParams
	}
	switch v.(type) {
	case string, bool, json.Number:
		return v, nil
	}
	return nil, errParams
}

// BuildInvocation turns request parameters into a command line.
func BuildInvocation(a *App, params map[string]json.RawMessage) (Invocation, error) {
	values := make(map[string]any, len(params))
	for name, raw := range params {
		if _, known := a.Params[name]; !known {
			return Invocation{}, errors.New("unknown parameter")
		}
		v, err := scalar(raw)
		if err != nil {
			return Invocation{}, fmt.Errorf("parameter %s: %w", name, err)
		}
		values[name] = v
	}
	inv := Invocation{Argv: append([]string{a.Exec}, a.Args...), Env: maps.Clone(a.Env)}
	var positional []string
	order := a.paramOrder
	if len(order) != len(a.Params) {
		order = slices.Sorted(maps.Keys(a.Params))
	}
	for _, name := range order {
		p := a.Params[name]
		v := values[name]
		if v == nil {
			if p.Required {
				return Invocation{}, fmt.Errorf("missing parameter %s", name)
			}
			v = p.Default
			if v == nil {
				continue
			}
		}
		s, ok := p.format(v)
		if !ok {
			return Invocation{}, fmt.Errorf("invalid parameter %s", name)
		}
		switch {
		case p.Positional:
			positional = []string{s}
		case p.Env != "":
			if inv.Env == nil {
				inv.Env = make(map[string]string)
			}
			inv.Env[p.Env] = s
		case p.Type == "bool":
			if v == true {
				inv.Argv = append(inv.Argv, p.Flag)
			}
		default:
			inv.Argv = append(inv.Argv, p.Flag, s)
		}
	}
	inv.Argv = append(inv.Argv, positional...)
	if a.AppDir != "" {
		if inv.Env == nil {
			inv.Env = make(map[string]string)
		}
		inv.Env["APP_DIR"] = a.AppDir
	}
	return inv, nil
}
