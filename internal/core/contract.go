package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

// Keywords Trellis adds to a var's JSON Schema. JSON Schema validators ignore
// unknown keywords, so the contract stays a plain JSON Schema.
const (
	KeySecret    = "x-secret"    // holds a vault reference; masked when shown
	KeyDimension = "x-dimension" // queryable on the intent
	KeyImmutable = "x-immutable" // can't change after creation
)

// SecretPattern is the only form a secret var may take: a vault reference.
const SecretPattern = "^vault:"

// SecretMask replaces a secret var's value whenever an intent is shown.
const SecretMask = "***"

// FieldError names one problem in a request, by envelope field or var.
type FieldError struct {
	Field   string
	Message string
}

// Contract is one version's contract: the vars users send and the outputs
// they get back, both JSON Schema 2020-12. Built once per version and reused;
// published versions never change.
type Contract struct {
	VarsSchema    map[string]any
	OutputsSchema map[string]any
	schema        *jsonschema.Schema
}

// NewContract compiles a contract as stored in intent_definitions.contract.
func NewContract(contractJSON []byte) (*Contract, error) {
	v, err := DecodeJSON(contractJSON)
	if err != nil {
		return nil, fmt.Errorf("contract: %w", err)
	}
	doc, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("contract: not an object")
	}
	vars, ok1 := doc["vars"].(map[string]any)
	outputs, ok2 := doc["outputs"].(map[string]any)
	if !ok1 || !ok2 {
		return nil, fmt.Errorf("contract: vars and outputs must be objects")
	}
	sch, err := CompileSchema(vars)
	if err != nil {
		return nil, fmt.Errorf("contract vars: %w", err)
	}
	return &Contract{VarsSchema: vars, OutputsSchema: outputs, schema: sch}, nil
}

// CompileSchema compiles one JSON Schema 2020-12 document.
func CompileSchema(doc map[string]any) (*jsonschema.Schema, error) {
	// Round-trip through the library's decoder so numbers are json.Number.
	raw, err := EncodeJSON(doc)
	if err != nil {
		return nil, err
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	if err := c.AddResource("contract.json", v); err != nil {
		return nil, err
	}
	return c.Compile("contract.json")
}

// properties returns the vars schema's properties.
func (c *Contract) properties() map[string]any {
	p, _ := c.VarsSchema["properties"].(map[string]any)
	return p
}

func (c *Contract) varsWith(key string) []string {
	var names []string
	for name, s := range c.properties() {
		if m, ok := s.(map[string]any); ok && m[key] == true {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// Secrets lists the vars marked secret.
func (c *Contract) Secrets() []string { return c.varsWith(KeySecret) }

// ImmutableVars lists the vars that can't change after creation.
func (c *Contract) ImmutableVars() []string { return c.varsWith(KeyImmutable) }

// DimensionVars lists the vars marked as dimensions.
func (c *Contract) DimensionVars() []string { return c.varsWith(KeyDimension) }

// Validate checks vars against the contract. Each problem names the var.
func (c *Contract) Validate(vars any) []FieldError {
	return ValidateSchema(c.schema, vars, "vars")
}

// ValidateSchema validates v and turns the errors into field errors, each
// field starting with prefix, such as "vars.retention_days".
func ValidateSchema(sch *jsonschema.Schema, v any, prefix string) []FieldError {
	err := sch.Validate(v)
	if err == nil {
		return nil
	}
	ve, ok := err.(*jsonschema.ValidationError)
	if !ok {
		return []FieldError{{Field: prefix, Message: err.Error()}}
	}
	var out []FieldError
	collectErrors(ve, prefix, &out)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Field < out[j].Field })
	return dedupe(out)
}

var printer = message.NewPrinter(language.English)

func collectErrors(e *jsonschema.ValidationError, prefix string, out *[]FieldError) {
	if len(e.Causes) > 0 {
		for _, c := range e.Causes {
			collectErrors(c, prefix, out)
		}
		return
	}
	at := fieldPath(prefix, e.InstanceLocation)
	switch k := e.ErrorKind.(type) {
	case *kind.Required:
		for _, m := range k.Missing {
			*out = append(*out, FieldError{Field: fieldPath(at, []string{m}), Message: "is required"})
		}
	case *kind.AdditionalProperties:
		for _, p := range k.Properties {
			*out = append(*out, FieldError{Field: fieldPath(at, []string{p}), Message: "is not allowed"})
		}
	case *kind.FalseSchema:
		*out = append(*out, FieldError{Field: at, Message: "is not allowed"})
	default:
		*out = append(*out, FieldError{Field: at, Message: e.ErrorKind.LocalizedString(printer)})
	}
}

// fieldPath turns an instance location into "vars.ports[0].name".
func fieldPath(prefix string, loc []string) string {
	var b strings.Builder
	b.WriteString(prefix)
	for _, seg := range loc {
		if _, err := strconv.Atoi(seg); err == nil {
			b.WriteString("[" + seg + "]")
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('.')
		}
		b.WriteString(seg)
	}
	return b.String()
}

func dedupe(in []FieldError) []FieldError {
	seen := map[FieldError]bool{}
	out := in[:0]
	for _, e := range in {
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	return out
}

// Mask returns a copy of vars with every secret var replaced by SecretMask.
func (c *Contract) Mask(vars map[string]any) map[string]any {
	out := make(map[string]any, len(vars))
	for k, v := range vars {
		out[k] = v
	}
	for _, s := range c.Secrets() {
		if _, ok := out[s]; ok {
			out[s] = SecretMask
		}
	}
	return out
}

// Dimensions returns the dimension vars' values as strings. A string stays
// as it is; any other value is written as JSON.
func (c *Contract) Dimensions(vars map[string]any) map[string]string {
	out := map[string]string{}
	for _, d := range c.DimensionVars() {
		v, ok := vars[d]
		if !ok || v == nil {
			continue
		}
		if s, ok := v.(string); ok {
			out[d] = s
			continue
		}
		b, _ := json.Marshal(v)
		out[d] = string(b)
	}
	return out
}

// IdempotencyKey returns the template-selected inputs from a prepared request.
// The database scopes this object by definition, across versions and teams.
func (c *Contract) IdempotencyKey(request []byte) ([]byte, error) {
	raw, exists := c.VarsSchema["x-idempotency-keys"]
	if !exists {
		return nil, nil
	}
	keys, ok := raw.([]any)
	if !ok || len(keys) == 0 {
		return nil, fmt.Errorf("invalid idempotency keys in contract")
	}
	var req struct{ Vars map[string]any }
	if err := json.Unmarshal(request, &req); err != nil {
		return nil, err
	}
	key := map[string]any{}
	for _, k := range keys {
		name, ok := k.(string)
		if !ok {
			return nil, fmt.Errorf("invalid idempotency key name")
		}
		value, ok := req.Vars[name].(string)
		if !ok {
			return nil, fmt.Errorf("idempotency input %s must be a string", name)
		}
		key[name] = value
	}
	return EncodeJSON(key)
}
