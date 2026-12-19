package core

import (
	"encoding/json"
	"fmt"
	"strconv"
)

// Envelope is a request as stored: its five fields.
type Envelope struct {
	Definition string
	Version    int32
	Team       string
	Name       string
	Vars       map[string]any // numbers as json.Number
}

// Prepare turns an envelope into the exact JSON stored in intents.request:
// top-level defaults are filled from the contract, and every
// number is written in its shortest exact form. Two requests that mean the
// same thing give the same bytes, so Postgres gives them the same hash.
// vars must already satisfy the contract.
func Prepare(env Envelope, c *Contract) ([]byte, error) {
	vars := make(map[string]any, len(env.Vars))
	for k, v := range env.Vars {
		vars[k] = v
	}
	for name, s := range c.properties() {
		schema, ok := s.(map[string]any)
		if !ok {
			continue
		}
		if def, has := schema["default"]; has {
			if _, sent := vars[name]; !sent {
				vars[name] = def
			}
		}
	}
	norm, err := NormalizeValue(vars)
	if err != nil {
		return nil, fmt.Errorf("vars: %w", err)
	}
	return EncodeJSON(map[string]any{
		"definition": env.Definition,
		"version":    json.Number(strconv.Itoa(int(env.Version))),
		"team":       env.Team,
		"name":       env.Name,
		"vars":       norm,
	})
}
