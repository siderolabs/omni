// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package omnictl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/blang/semver/v4"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/protobuf"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/sergi/go-diff/diffmatchpatch"
	"github.com/siderolabs/gen/ensure"
	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v4"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/siderolabs/omni/client/internal/safeout"
	"github.com/siderolabs/omni/client/pkg/client"
	"github.com/siderolabs/omni/client/pkg/omnictl/internal/access"
	"github.com/siderolabs/omni/client/pkg/omnictl/output"
	"github.com/siderolabs/omni/client/pkg/version"
)

var applyCmdFlags struct {
	resFile string
	options options
}

// applyCmd represents apply config command.
var applyCmd = &cobra.Command{
	Use:   "apply",
	Short: "Create or update resource using YAML file or directory as an input",
	Long: `Create or update resources using YAML file(s) as input.

	If a file is specified, only that file will be processed.
	If a directory is specified, all YAML files (*.yaml, *.yml) in the directory
	and its subdirectories will be processed recursively. Each file is processed
	independently, similar to kubectl behavior.`,
	Args: cobra.NoArgs,
	RunE: func(*cobra.Command, []string) error {
		if applyCmdFlags.options.dryRun {
			applyCmdFlags.options.verbose = true
		}

		return access.WithClient(applyConfigFiles)
	},
}

func discoverFiles(path string) ([]string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}

	if !info.IsDir() {
		return []string{path}, nil
	}

	var files []string

	err = filepath.WalkDir(path, func(filePath string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() {
			return nil
		}

		ext := strings.ToLower(filepath.Ext(filePath))
		if ext == ".yaml" || ext == ".yml" {
			files = append(files, filePath)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	if len(files) == 0 {
		return nil, fmt.Errorf("no YAML files found in directory %q", path)
	}

	return files, nil
}

func applyConfigFiles(ctx context.Context, client *client.Client, serverInfo access.ServerInfo) error {
	files, err := discoverFiles(applyCmdFlags.resFile)
	if err != nil {
		return fmt.Errorf("failed to discover yaml files from %q: %w", applyCmdFlags.resFile, err)
	}

	if applyCmdFlags.options.verbose {
		safeout.Printf("Processing %d resource file(s)\n", len(files))
	}

	// Process each file independently
	for _, file := range files {
		if applyCmdFlags.options.verbose {
			safeout.Printf("Applying resources from: %s\n", file)
		}

		yamlRaw, err := os.ReadFile(file)
		if err != nil {
			return fmt.Errorf("failed to read resource yaml file %q: %w", file, err)
		}

		err = applyConfigFromBytes(ctx, client, serverInfo, yamlRaw)
		if err != nil {
			return fmt.Errorf("failed to apply resources from file %q: %w", file, err)
		}
	}

	return nil
}

func applyConfigFromBytes(ctx context.Context, client *client.Client, serverInfo access.ServerInfo, yamlRaw []byte) error {
	st := client.Omni().State()
	dec := yaml.NewDecoder(bytes.NewReader(yamlRaw))

	var resources []resource.Resource

	for {
		res := yamlResource{prettySpec: prettySpecFlag}

		err := dec.Decode(&res)
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return withVersionHint(err, serverInfo)
		}

		// an empty document
		if res.res == nil {
			continue
		}

		resources = append(resources, res.res)
	}

	for _, res := range resources {
		got, err := st.Get(ctx, res.Metadata())
		code := status.Code(err)

		switch {
		case err == nil:
			if err = updateResource(ctx, st, got, res, applyCmdFlags.options); err != nil {
				return fmt.Errorf("failed to update resource '%s' '%s': %w", res.Metadata().ID(), res.Metadata().Type(), err)
			}
		case state.IsNotFoundError(err):
			if err = createResource(ctx, st, res, applyCmdFlags.options); err != nil {
				return fmt.Errorf("failed to create resource '%s' '%s': %w", res.Metadata().ID(), res.Metadata().Type(), err)
			}
		case code == codes.PermissionDenied || code == codes.Unauthenticated:
			// The caller does not have read access. Fall back to attempting a
			// blind create. If the resource already exists, the create will
			// fail with a conflict, which means it exists but we cannot read
			// it to update it; surface a helpful error.
			createErr := createResource(ctx, st, res, applyCmdFlags.options)
			if createErr == nil {
				continue
			}

			if state.IsConflictError(createErr) {
				return fmt.Errorf("resource '%s' '%s' already exists and cannot be read (%w); destroy it before applying again",
					res.Metadata().ID(), res.Metadata().Type(), err)
			}

			return fmt.Errorf("failed to create resource '%s' '%s': %w", res.Metadata().ID(), res.Metadata().Type(), createErr)
		default:
			return fmt.Errorf("failed to get resource '%s' '%s': %w", res.Metadata().ID(), res.Metadata().Type(), err)
		}
	}

	return nil
}

// withVersionHint adds a hint to a decoding error when omnictl and the backend differ in major or minor version,
// as a resource type added or removed in between is registered in only one of them.
func withVersionHint(err error, serverInfo access.ServerInfo) error {
	clientVersion, parseErr := semver.ParseTolerant(version.Tag)
	backendVersion := serverInfo.Version

	if parseErr != nil || (clientVersion.Major == backendVersion.Major && clientVersion.Minor == backendVersion.Minor) {
		return err
	}

	return fmt.Errorf("%w (omnictl %s differs from the backend %s, the resource type might be registered in only one of them, use a matching omnictl)",
		err, clientVersion, backendVersion)
}

type options struct {
	dryRun  bool
	verbose bool
}

func createResource(ctx context.Context, st state.State, res resource.Resource, opts options) error {
	if opts.verbose {
		out, err := marshalResource(res)
		if err != nil {
			return err
		}

		safeout.Printf("Creating resource '%s'\n\n%s\n\n", res.Metadata().ID(), out)
	}

	if opts.dryRun {
		return nil
	}

	if err := st.Create(ctx, res); err != nil {
		return err
	}

	return nil
}

func updateResource(ctx context.Context, st state.State, got resource.Resource, res resource.Resource, opts options) error {
	if opts.verbose {
		outGot, err := marshalResource(got)
		if err != nil {
			return err
		}

		outRes, err := marshalResource(res)
		if err != nil {
			return err
		}

		// the diff is colored, so the resources are escaped before diffing and the result is written to the raw stream
		dmp := diffmatchpatch.New()
		diffs := dmp.DiffMain(safeout.String(outGot), safeout.String(outRes), false)

		fmt.Fprintf(os.Stdout, "Updating resource '%s'\n\n%s\n\n", safeout.Cell(res.Metadata().ID()), dmp.DiffPrettyText(diffs)) //nolint:forbidigo // colored output
	}

	if opts.dryRun {
		return nil
	}

	res.Metadata().SetVersion(got.Metadata().Version())

	if err := st.Update(ctx, res); err != nil {
		return err
	}

	return nil
}

// yamlResource decodes a resource with the spec in the format of `--pretty-spec` or in the default one.
type yamlResource struct {
	res        resource.Resource
	prettySpec bool
}

// UnmarshalYAML implements yaml.Unmarshaler.
func (r *yamlResource) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode || len(node.Content) != 4 {
		return errors.New("expected a mapping with only metadata and spec")
	}

	var doc struct {
		Metadata yaml.Node `yaml:"metadata"`
		Spec     yaml.Node `yaml:"spec"`
	}

	if err := node.Decode(&doc); err != nil {
		return err
	}

	if doc.Metadata.Kind != yaml.MappingNode || doc.Spec.Kind != yaml.MappingNode {
		return errors.New("expected a mapping with only metadata and spec")
	}

	var md resource.Metadata

	if err := md.UnmarshalYAML(&doc.Metadata); err != nil {
		return fmt.Errorf("failed to unmarshal metadata: %w", err)
	}

	res, err := protobuf.CreateResource(md.Type())
	if err != nil {
		return fmt.Errorf("failed to create resource: %w", err)
	}

	*res.Metadata() = md

	if err = decodeSpec(res, &doc.Spec, r.prettySpec); err != nil {
		return fmt.Errorf("failed to unmarshal spec: %w", err)
	}

	r.res = res

	return nil
}

func decodeSpec(res resource.Resource, node *yaml.Node, prettySpec bool) error {
	// allocates the spec value, which is nil after protobuf.CreateResource
	if unmarshaler, ok := res.Spec().(protobuf.ProtoUnmarshaler); ok {
		if err := unmarshaler.UnmarshalProto(nil); err != nil {
			return err
		}
	}

	msg, ok, err := output.ProtoSpec(res)
	if err != nil {
		return err
	}

	if !ok {
		return node.Decode(res.Spec())
	}

	if prettySpec {
		if err = decodePrettySpec(node, msg); err != nil {
			// protojson puts a non-breaking space into its errors on purpose
			return fmt.Errorf("%s (a spec in the default format needs --pretty-spec=false)", strings.ReplaceAll(err.Error(), "\u00a0", " "))
		}

		return nil
	}

	// strict, so that the keys of the pretty format are not dropped silently
	if err = node.Load(msg, yaml.WithKnownFields()); err != nil {
		return fmt.Errorf("%w (a spec in the pretty format needs --pretty-spec)", err)
	}

	return nil
}

func decodePrettySpec(node *yaml.Node, msg proto.Message) error {
	keepTimestampsAsStrings(node)

	var value any

	if err := node.Decode(&value); err != nil {
		return err
	}

	data, err := json.Marshal(value)
	if err != nil {
		return err
	}

	return protojson.Unmarshal(data, msg)
}

// keepTimestampsAsStrings stops decoding into any from turning date-like values into time.Time.
func keepTimestampsAsStrings(node *yaml.Node) {
	if node.Kind == yaml.ScalarNode && node.ShortTag() == "!!timestamp" {
		node.Tag = "!!str"
	}

	for _, child := range node.Content {
		keepTimestampsAsStrings(child)
	}
}

func marshalResource(res resource.Resource) (string, error) {
	yamlRes, err := output.MarshalYAML(res, prettySpecFlag)
	if err != nil {
		return "", fmt.Errorf("failed to marshal resource '%s' '%s': %w", res.Metadata().ID(), res.Metadata().Type(), err)
	}

	out, err := yaml.Marshal(yamlRes)
	if err != nil {
		return "", fmt.Errorf("failed to marshal resource '%s' '%s': %w", res.Metadata().ID(), res.Metadata().Type(), err)
	}

	return string(out), nil
}

func init() {
	applyCmd.PersistentFlags().StringVarP(&applyCmdFlags.resFile, "file", "f", "", "Resource file or directory to load and apply")
	applyCmd.PersistentFlags().BoolVarP(&applyCmdFlags.options.verbose, "verbose", "v", false, "Verbose output")
	applyCmd.PersistentFlags().BoolVarP(&applyCmdFlags.options.dryRun, "dry-run", "d", false, "Dry run, implies verbose")
	addPrettySpecFlag(applyCmd)
	ensure.NoError(applyCmd.MarkPersistentFlagRequired("file"))

	RootCmd.AddCommand(applyCmd)
}
