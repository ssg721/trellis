// Package apispec embeds the API spec, so the server validates requests
// against the same file the code is generated from.
package apispec

import _ "embed"

// OpenAPI is api/openapi.yaml.
//
//go:embed openapi.yaml
var OpenAPI []byte
