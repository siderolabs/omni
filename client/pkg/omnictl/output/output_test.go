// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package output_test

import (
	"bytes"
	"testing"
	"unicode"

	"github.com/cosi-project/runtime/pkg/resource/protobuf"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"

	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omnictl/output"
)

// TestNoFormatRendersControlCharacters pins the decision in NewWriter about which
// output formats are filtered.
//
// A resource comes from the API, so its ID is untrusted. The JSON and YAML encoders
// escape control characters themselves, the table and jsonpath writers render values
// verbatim and need the filter. Every format has to come out inert, however it gets there.
func TestNoFormatRendersControlCharacters(t *testing.T) {
	t.Parallel()

	// OSC 52 writes the operator's clipboard, the bare CR overwrites the line omnictl printed itself.
	const payload = "machine\x1b]52;c;RjM=\x07\x1b[2Jjunk\rOVERWRITTEN"

	for _, format := range []string{"table", "yaml", "json", "jsonpath={.metadata.id}"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer

			out, err := output.NewWriter(format, &buf)
			require.NoError(t, err)

			require.NoError(t, out.WriteResource(omni.NewMachine(payload), state.Created))
			require.NoError(t, out.Flush())

			assert.NotEmpty(t, buf.String())

			for _, r := range buf.String() {
				assert.True(t, r == '\n' || r == '\t' || unicode.IsPrint(r), "rune %U reached the terminal in %s output", r, format)
			}
		})
	}
}

// TestJSONPathScalarEscaped covers the scalar branch of the jsonpath writer, which prints
// the value with no encoder in front of it.
func TestJSONPathScalarEscaped(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	out, err := output.NewWriter("jsonpath={.metadata.id}", &buf)
	require.NoError(t, err)

	require.NoError(t, out.WriteResource(omni.NewMachine("machine\x1b[2Jwiped"), state.Created))
	require.NoError(t, out.Flush())

	assert.Equal(t, `machine\x1b[2Jwiped`+"\n", buf.String())
}

// TestJSONPathPassthrough makes sure an ordinary value is untouched, so `-o jsonpath=` stays usable from a script.
func TestJSONPathPassthrough(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	out, err := output.NewWriter("jsonpath={.metadata.id}", &buf)
	require.NoError(t, err)

	require.NoError(t, out.WriteResource(omni.NewMachine("machine-1"), state.Created))
	require.NoError(t, out.Flush())

	assert.Equal(t, "machine-1\n", buf.String())
}

// TestMetadataRoundTrip makes sure that the metadata survives being printed and read back the way "omnictl apply" does it.
//
// The values are the ones which YAML takes for something else than a string when they are not quoted.
func TestMetadataRoundTrip(t *testing.T) {
	t.Parallel()

	for _, format := range []string{"yaml", "json"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()

			machine := omni.NewMachine("0755")
			machine.Metadata().Finalizers().Add("1.10")

			for key, value := range map[string]string{
				"empty": "",
				"float": "1.10",
				"hex":   "0x10",
				"octal": "0755",
				"bool":  "True",
				"null":  "null",
			} {
				machine.Metadata().Labels().Set(key, value)
				machine.Metadata().Annotations().Set(key, value)
			}

			var buf bytes.Buffer

			out, err := output.NewWriter(format, &buf)
			require.NoError(t, err)

			require.NoError(t, out.WriteResource(machine, state.Created))
			require.NoError(t, out.Flush())

			var decoded protobuf.YAMLResource

			require.NoError(t, yaml.Unmarshal(buf.Bytes(), &decoded))

			md := decoded.Resource().Metadata()

			assert.Empty(t, md.Owner())
			assert.Equal(t, machine.Metadata().ID(), md.ID())
			assert.Equal(t, machine.Metadata().Labels().Raw(), md.Labels().Raw())
			assert.Equal(t, machine.Metadata().Annotations().Raw(), md.Annotations().Raw())
			assert.Equal(t, *machine.Metadata().Finalizers(), *md.Finalizers())
		})
	}
}
