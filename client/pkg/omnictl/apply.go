// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package omnictl

import (
	"bytes"
	"context"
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

	"github.com/siderolabs/omni/client/internal/safeout"
	"github.com/siderolabs/omni/client/pkg/client"
	"github.com/siderolabs/omni/client/pkg/omnictl/internal/access"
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
		var res protobuf.YAMLResource

		err := dec.Decode(&res)
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return withUpdateHint(err, serverInfo)
		}

		resources = append(resources, res.Resource())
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

// withUpdateHint adds a hint to update omnictl to a decoding error when the backend is at least one minor release ahead,
// as resource types added after the omnictl release are not registered in it.
func withUpdateHint(err error, serverInfo access.ServerInfo) error {
	clientVersion, parseErr := semver.ParseTolerant(version.Tag)
	backendVersion := serverInfo.Version
	backendNewer := backendVersion.Major > clientVersion.Major || (backendVersion.Major == clientVersion.Major && backendVersion.Minor > clientVersion.Minor)

	if parseErr != nil || !backendNewer {
		return err
	}

	return fmt.Errorf("%w (omnictl %s is older than the backend %s, update omnictl if the resource type is newer)", err, clientVersion, backendVersion)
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

func marshalResource(res resource.Resource) (string, error) {
	yamlRes, err := resource.MarshalYAML(res)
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
	ensure.NoError(applyCmd.MarkPersistentFlagRequired("file"))

	RootCmd.AddCommand(applyCmd)
}
