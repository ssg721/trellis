package azuretest

import (
	"maps"
	"regexp"
	"strings"
)

// template is an ARM template, as far as the stand-in runs one: a single
// resource whose values come from parameters.
type template struct {
	Schema     string `json:"$schema"`
	Parameters map[string]struct{ Type string }
	Resources  []map[string]any
}

var expressionRE = regexp.MustCompile(`^\[parameters\('(\w+)'\)(?:\.(\w+))?\]$`)

// evaluate returns the resource the template makes in scope, or the code of
// what is wrong with it.
func (t template) evaluate(scope string, params map[string]any) (id string, resource map[string]any, bad string) {
	inGroup := groupRE.MatchString(scope)
	if len(t.Resources) != 1 || strings.Contains(t.Schema, "subscription") == inGroup {
		return "", nil, "InvalidTemplate"
	}
	for name := range params {
		if _, declared := t.Parameters[name]; !declared {
			return "", nil, "InvalidTemplate"
		}
	}
	resource = map[string]any{}
	for field, v := range t.Resources[0] {
		s, ok := v.(string)
		if !ok {
			return "", nil, "InvalidTemplate"
		}
		if !strings.HasPrefix(s, "[") {
			resource[field] = s
			continue
		}
		m := expressionRE.FindStringSubmatch(s)
		if m == nil || field == "type" || field == "apiVersion" {
			return "", nil, "InvalidTemplate"
		}
		value, given := params[m[1]]
		if m[2] != "" {
			object, _ := value.(map[string]any)
			value, given = object[m[2]]
		}
		if !given {
			return "", nil, "InvalidTemplate"
		}
		resource[field] = value
	}
	typ, _ := resource["type"].(string)
	name, _ := resource["name"].(string)
	taggable, known := types[typ]
	if !known {
		return "", nil, "InvalidResourceType"
	}
	if resource["tags"] != nil && !taggable {
		return "", nil, "InvalidRequestContent"
	}
	if on, ok := resource["scope"].(string); ok {
		scope = on
		delete(resource, "scope")
	}
	if id = resourceID(scope, typ, name); id == "" {
		return "", nil, "MismatchingResourceSegments"
	}
	delete(resource, "apiVersion")
	resource["id"] = id
	resource["name"] = name[strings.LastIndex(name, "/")+1:]
	inner, _ := resource["properties"].(map[string]any)
	if inner = maps.Clone(inner); inner == nil {
		inner = map[string]any{}
	}
	inner["provisioningState"] = "Succeeded"
	if typ == "Microsoft.Storage/storageAccounts" {
		inner["primaryEndpoints"] = map[string]any{"blob": "https://" + name + ".blob.core.windows.net/"}
	}
	resource["properties"] = inner
	return id, resource, ""
}
