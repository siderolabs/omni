// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package output

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/meta"
	"github.com/cosi-project/runtime/pkg/resource/protobuf"
	"github.com/cosi-project/runtime/pkg/state"
	yaml "go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protopath"
	"google.golang.org/protobuf/reflect/protorange"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/siderolabs/omni/client/internal/safeout"
)

// YAML outputs resources in YAML format.
type YAML struct {
	w          io.Writer
	needDashes bool
	withEvents bool
	prettySpec bool
}

// NewYAML initializes YAML resource output.
func NewYAML(w io.Writer, prettySpec bool) *YAML {
	return &YAML{w: w, prettySpec: prettySpec}
}

// WriteHeader implements output.Writer interface.
func (y *YAML) WriteHeader(_ *meta.ResourceDefinition, withEvents bool) error {
	y.withEvents = withEvents

	return nil
}

// WriteResource implements output.Writer interface.
func (y *YAML) WriteResource(r resource.Resource, event state.EventType) error {
	out, err := MarshalYAML(r, y.prettySpec)
	if err != nil {
		return err
	}

	if y.needDashes {
		fmt.Fprintln(y.w, "---") //nolint:errcheck
	}

	y.needDashes = true

	if y.withEvents {
		fmt.Fprintf(y.w, "event: %s\n", strings.ToLower(event.String())) //nolint:errcheck
	}

	return yaml.NewEncoder(y.w).Encode(out)
}

// Flush implements output.Writer interface.
func (y *YAML) Flush() error {
	return nil
}

// MarshalYAML marshals the resource like resource.MarshalYAML.
//
// If prettySpec is set, the spec uses the protobuf JSON mapping: camelCase keys, enum names, and durations and timestamps as strings.
// Unset fields are included, unset messages as null.
func MarshalYAML(r resource.Resource, prettySpec bool) (any, error) {
	if !prettySpec {
		return resource.MarshalYAML(r)
	}

	msg, ok, err := ProtoSpec(r)
	if err != nil {
		return nil, err
	}

	if !ok {
		return resource.MarshalYAML(r)
	}

	// the YAML from the server has the fields of a newer Omni, protojson would drop them
	if hasUnknownFields(msg.ProtoReflect()) {
		fmt.Fprintf(safeout.Stderr(), "[WARN] %s has fields unknown to this omnictl, showing it in the default format.\n", resource.String(r))

		return resource.MarshalYAML(r)
	}

	data, err := protojson.MarshalOptions{EmitUnpopulated: true}.Marshal(msg)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal the spec of %s: %w", resource.String(r), err)
	}

	var node yaml.Node

	if err = yaml.Unmarshal(data, &node); err != nil {
		return nil, fmt.Errorf("failed to convert the spec of %s to YAML: %w", resource.String(r), err)
	}

	spec := node.Content[0]

	resetStyle(spec)

	return &struct {
		Metadata *resource.Metadata `yaml:"metadata"`
		Spec     *yaml.Node         `yaml:"spec"`
	}{
		Metadata: r.Metadata(),
		Spec:     spec,
	}, nil
}

var errUnknownFields = errors.New("unknown fields")

func hasUnknownFields(msg protoreflect.Message) bool {
	return protorange.Range(msg, func(values protopath.Values) error {
		if m, ok := values.Index(-1).Value.Interface().(protoreflect.Message); ok && len(m.GetUnknown()) > 0 {
			return errUnknownFields
		}

		return nil
	}) != nil
}

// ProtoSpec returns the protobuf message of the resource spec.
//
// It returns false if the spec is not a protobuf message or if it has its own YAML format.
func ProtoSpec(r resource.Resource) (proto.Message, bool, error) {
	if protoRes, ok := r.(*protobuf.Resource); ok {
		typed, err := protobuf.UnmarshalResource(protoRes)
		if err != nil {
			return nil, false, fmt.Errorf("failed to unmarshal %s: %w", resource.String(r), err)
		}

		r = typed
	}

	spec, ok := r.Spec().(interface{ GetValue() proto.Message })
	if !ok {
		return nil, false, nil
	}

	msg := spec.GetValue()

	if _, ok = msg.(yaml.Marshaler); ok {
		return nil, false, nil
	}

	return msg, true, nil
}

// resetStyle drops the flow and quoting styles of the JSON input, so that the encoder writes block style YAML.
func resetStyle(node *yaml.Node) {
	node.Style = 0

	for _, child := range node.Content {
		resetStyle(child)
	}
}
