// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package jsonschema_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/internal/pkg/jsonschema"
)

func TestParseRejectsExternalReferences(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		schema string
	}{
		{
			name:   "file reference",
			schema: `{"$ref":"file:///etc/hostname"}`,
		},
		{
			name:   "http reference",
			schema: `{"$ref":"http://example.com/schema.json"}`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := jsonschema.Parse("test", tt.schema)
			require.Error(t, err)
			assert.ErrorContains(t, err, "external schema references are not allowed")
		})
	}
}

func TestParseHandlesLocalAndCyclicDefinitions(t *testing.T) {
	t.Parallel()

	sch, err := jsonschema.Parse("local", `{
		"type": "object",
		"definitions": {
			"port": {"type": "integer", "minimum": 1},
			"cycle": {"$ref": "#/definitions/cycle"}
		},
		"properties": {
			"port": {"$ref": "#/definitions/port", "x-cli-flag": "port"},
			"cycle": {"$ref": "#/definitions/cycle"}
		}
	}`)
	require.NoError(t, err)
	assert.Equal(t, "port", sch.FlagName("/port"))
	require.NoError(t, sch.Validate("port: 80\n"))
	require.Error(t, sch.Validate("port: 0\n"))

	_, err = jsonschema.Parse("branching-cycle", `{
		"definitions": {
			"a": {
				"type": "object",
				"x-cli-flag": "f",
				"properties": {
					"p0": {"$ref": "#/definitions/a"},
					"p1": {"$ref": "#/definitions/a"}
				}
			}
		},
		"type": "object",
		"properties": {
			"root": {"$ref": "#/definitions/a"}
		}
	}`)
	require.ErrorContains(t, err, "exceeds maximum property traversal budget")

	longName := strings.Repeat("a", 1000)
	_, err = jsonschema.Parse("long-name-cycle", fmt.Sprintf(`{
		"definitions": {
			"a": {
				"type": "object",
				"properties": {
					"%s": {"$ref": "#/definitions/a"}
				}
			}
		},
		"type": "object",
		"properties": {
			"root": {"$ref": "#/definitions/a"}
		}
	}`, longName))
	require.ErrorContains(t, err, "exceeds maximum property traversal budget")
}
