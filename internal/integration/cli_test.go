// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/google/uuid"
	"github.com/siderolabs/go-api-signature/pkg/pgp"
	"github.com/siderolabs/go-api-signature/pkg/serviceaccount"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/siderolabs/omni/client/api/omni/management"
	"github.com/siderolabs/omni/client/api/omni/specs"
	pkgaccess "github.com/siderolabs/omni/client/pkg/access"
	"github.com/siderolabs/omni/client/pkg/access/role"
	"github.com/siderolabs/omni/client/pkg/client"
	clientconstants "github.com/siderolabs/omni/client/pkg/constants"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/pkg/auth"
)

func runCmd(ctx context.Context, path, endpoint, key string, args ...string) (bytes.Buffer, bytes.Buffer, error) {
	return runCmdWithEnv(ctx, nil, path, endpoint, key, args...)
}

func runCmdWithEnv(ctx context.Context, env []string, path, endpoint, key string, args ...string) (bytes.Buffer, bytes.Buffer, error) {
	var stdout, stderr bytes.Buffer

	args = append([]string{"--insecure-skip-tls-verify"}, args...)

	cmd := exec.CommandContext(
		ctx,
		path,
		args...,
	)

	cmd.Stdin = nil
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	tempHomeDir, err := os.MkdirTemp("", "cli-test")
	if err != nil {
		return stdout, stderr, fmt.Errorf("failed to create temp home dir: %w", err)
	}
	defer os.RemoveAll(tempHomeDir) //nolint:errcheck

	cmd.Env = append([]string{
		fmt.Sprintf("HOME=%s", tempHomeDir),
		fmt.Sprintf("OMNI_ENDPOINT=%s", endpoint),
		fmt.Sprintf("OMNI_SERVICE_ACCOUNT_KEY=%s", key),
	}, env...)

	err = cmd.Start()
	if err != nil {
		return stdout, stderr, err
	}

	err = cmd.Wait()

	return stdout, stderr, err
}

func createServiceAccount(ctx context.Context, t *testing.T, client *client.Client, name string, role role.Role) string {
	// generate a new PGP key with long lifetime
	comment := fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH)

	serviceAccountEmail := name + pkgaccess.ServiceAccountNameSuffix

	key, err := pgp.GenerateKey(name, comment, serviceAccountEmail, auth.ServiceAccountMaxAllowedLifetime)
	require.NoError(t, err)

	armoredPublicKey, err := key.ArmorPublic()

	require.NoError(t, err)

	// create service account with the generated key
	_, err = client.Management().CreateServiceAccount(ctx, name, armoredPublicKey, string(role))
	require.NoError(t, err)

	encodedKey, err := serviceaccount.Encode(name, key)
	require.NoError(t, err)

	return encodedKey
}

// AssertInstallationMediaPresetCLI verifies the `omnictl media` CLI: preset create/list/delete and download from a preset.
func AssertInstallationMediaPresetCLI(testCtx context.Context, client *client.Client, omnictlPath, httpEndpoint string) TestFunc {
	return func(t *testing.T) {
		t.Parallel()

		if omnictlPath == "" {
			t.Skip()
		}

		presetName := "test-preset-" + uuid.NewString()
		name := "test-" + uuid.NewString()

		key := createServiceAccount(testCtx, t, client, name, role.Admin)

		// Create a preset
		stdout, stderr, err := runCmd(
			testCtx,
			omnictlPath,
			httpEndpoint,
			key,
			"media", "preset", "create", presetName,
			"--arch", "amd64",
			"--talos-version", clientconstants.DefaultTalosVersion,
		)
		require.NoErrorf(t, err, "failed to create preset. stdout: %q | stderr: %q", stdout.String(), stderr.String())

		// List presets and verify ours exists
		stdout, stderr, err = runCmd(
			testCtx,
			omnictlPath,
			httpEndpoint,
			key,
			"media", "preset", "list",
		)
		require.NoErrorf(t, err, "failed to list presets. stdout: %q | stderr: %q", stdout.String(), stderr.String())
		require.Contains(t, stdout.String(), presetName)

		// Wide list output should include extra columns
		stdout, stderr, err = runCmd(
			testCtx,
			omnictlPath,
			httpEndpoint,
			key,
			"media", "preset", "list", "-o", "wide",
		)
		require.NoErrorf(t, err, "failed to list presets wide. stdout: %q | stderr: %q", stdout.String(), stderr.String())
		require.Contains(t, stdout.String(), "PLATFORM/OVERLAY")
		require.Contains(t, stdout.String(), "KERNEL ARGS")

		// Download from preset
		output := filepath.Join(t.TempDir(), "preset-download.iso")

		stdout, stderr, err = runCmd(
			testCtx,
			omnictlPath,
			httpEndpoint,
			key,
			"media", "download", presetName,
			"--format", "iso",
			"--output", output,
		)
		require.NoErrorf(t, err, "failed to download from preset. stdout: %q | stderr: %q", stdout.String(), stderr.String())

		res, err := os.Stat(output)
		require.NoError(t, err)
		require.Greater(t, res.Size(), int64(1024*1024))

		// Delete the preset
		stdout, stderr, err = runCmd(
			testCtx,
			omnictlPath,
			httpEndpoint,
			key,
			"media", "preset", "delete", presetName,
		)
		require.NoErrorf(t, err, "failed to delete preset. stdout: %q | stderr: %q", stdout.String(), stderr.String())

		// Verify deletion
		stdout, stderr, err = runCmd(
			testCtx,
			omnictlPath,
			httpEndpoint,
			key,
			"media", "preset", "list",
		)
		require.NoErrorf(t, err, "failed to list presets after deletion. stdout: %q | stderr: %q", stdout.String(), stderr.String())
		require.NotContains(t, stdout.String(), presetName)

		// --platform and --overlay are mutually exclusive
		_, stderr, err = runCmd(
			testCtx,
			omnictlPath,
			httpEndpoint,
			key,
			"media", "preset", "create", "test-mutex-"+uuid.NewString(),
			"--arch", "amd64",
			"--platform", "aws",
			"--overlay", "rpi_generic",
		)
		require.Error(t, err, "create with --platform and --overlay should fail")
		require.Contains(t, stderr.String(), "cannot be used together")

		// Deleting a non-existent preset should be a no-op
		stdout, stderr, err = runCmd(
			testCtx,
			omnictlPath,
			httpEndpoint,
			key,
			"media", "preset", "delete", "does-not-exist-"+uuid.NewString(),
		)
		require.NoError(t, err, "deleting a non-existent preset should succeed")

		// Cloud preset on AWS rejects secure boot (AWS does not support it)
		_, stderr, err = runCmd(
			testCtx,
			omnictlPath,
			httpEndpoint,
			key,
			"media", "preset", "create", "test-aws-sb-"+uuid.NewString(),
			"--arch", "amd64",
			"--platform", "aws",
			"--secureboot",
		)
		require.Error(t, err, "AWS preset with --secureboot should be rejected")
		require.Contains(t, stderr.String(), "does not support secure boot")

		// Unknown Talos version is rejected up front
		_, stderr, err = runCmd(
			testCtx,
			omnictlPath,
			httpEndpoint,
			key,
			"media", "preset", "create", "test-bad-version-"+uuid.NewString(),
			"--arch", "amd64",
			"--talos-version", "9.99.99",
		)
		require.Error(t, err, "create with unknown Talos version should be rejected")
		require.Contains(t, stderr.String(), `unknown Talos version "9.99.99"`)

		// Preset created without --talos-version uses the CLI default
		defaultsPreset := "test-defaults-" + uuid.NewString()

		stdout, stderr, err = runCmd(
			testCtx,
			omnictlPath,
			httpEndpoint,
			key,
			"media", "preset", "create", defaultsPreset, "--arch", "amd64",
		)
		require.NoErrorf(t, err, "failed to create defaults preset. stdout: %q | stderr: %q", stdout.String(), stderr.String())

		t.Cleanup(func() {
			//nolint:errcheck
			runCmd(testCtx, omnictlPath, httpEndpoint, key, "media", "preset", "delete", defaultsPreset)
		})

		// Download with --arch and --extensions overrides
		archOverrideOutput := filepath.Join(t.TempDir(), "arch-override.iso")

		stdout, stderr, err = runCmd(
			testCtx,
			omnictlPath,
			httpEndpoint,
			key,
			"media", "download", defaultsPreset,
			"--format", "iso",
			"--arch", "arm64",
			"--extensions", "qemu-guest-agent",
			"--extensions", "intel-ucode",
			"--output", archOverrideOutput,
		)
		require.NoErrorf(t, err, "download with overrides failed. stdout: %q | stderr: %q", stdout.String(), stderr.String())

		res, err = os.Stat(archOverrideOutput)
		require.NoError(t, err)
		require.Greater(t, res.Size(), int64(1024*1024))
	}
}

// AssertSecurityCLI verifies the `omnictl security` CLI (scan/sbom/vex) against a real schematic
// known to the enterprise image factory: the empty schematic (no extensions/overlay) for the
// default Talos version, which every base image build in this suite already resolves, so its
// scan/SBOM/VEX are real factory data, not stubs.
//
// Only meaningful against an enterprise factory - the suite this belongs to,
// testSecurityArtifacts, is only ever selected by the enterprise-cron workflow, so there's no
// runtime enterprise check here.
func AssertSecurityCLI(testCtx context.Context, client *client.Client, omnictlPath, httpEndpoint string) TestFunc {
	return func(t *testing.T) {
		t.Parallel()

		if omnictlPath == "" {
			t.Skip()
		}

		resp, err := client.Management().CreateSchematic(testCtx, &management.CreateSchematicRequest{
			TalosVersion: clientconstants.DefaultTalosVersion,
		})
		require.NoError(t, err, "failed to create the empty schematic")

		schematicID := resp.SchematicId

		name := "test-" + uuid.NewString()
		key := createServiceAccount(testCtx, t, client, name, role.Admin)

		t.Run("Scan", func(t *testing.T) {
			t.Parallel()

			// Default output is the severity table.
			stdout, stderr, err := runCmd(
				testCtx, omnictlPath, httpEndpoint, key,
				"security", "scan",
				"--schematic", schematicID,
				"--talos-version", clientconstants.DefaultTalosVersion,
				"--arch", "amd64",
			)
			require.NoErrorf(t, err, "stdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
			require.Contains(t, stdout.String(), "CRITICAL")

			// -o json always prints a JSON array of {schematicId, arch, version, report,
			// upgradeCandidates}, one entry per target fetched - here, one.
			stdout, stderr, err = runCmd(
				testCtx, omnictlPath, httpEndpoint, key,
				"security", "scan",
				"--schematic", schematicID,
				"--talos-version", clientconstants.DefaultTalosVersion,
				"--arch", "amd64",
				"-o", "json",
			)
			require.NoErrorf(t, err, "stdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())

			var results []struct {
				Report struct {
					Matches []any `json:"matches"`
				} `json:"report"`
			}
			require.NoError(t, json.Unmarshal(stdout.Bytes(), &results), "not a JSON array of scan results: %s", stdout.String())
			require.Len(t, results, 1)
		})

		t.Run("SBOM", func(t *testing.T) {
			t.Parallel()

			stdout, stderr, err := runCmd(
				testCtx, omnictlPath, httpEndpoint, key,
				"security", "sbom",
				"--schematic", schematicID,
				"--talos-version", clientconstants.DefaultTalosVersion,
				"--arch", "amd64",
			)
			require.NoErrorf(t, err, "stdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())

			// Always a JSON array of {schematicId, arch, version, sbom}, one entry per bundle
			// fetched - here, one.
			var results []struct {
				SBOM json.RawMessage `json:"sbom"`
			}
			require.NoError(t, json.Unmarshal(stdout.Bytes(), &results), "not a JSON array of SBOM results: %s", stdout.String())
			require.Len(t, results, 1)
			require.NotEmpty(t, results[0].SBOM)
		})

		t.Run("VEX", func(t *testing.T) {
			t.Parallel()

			stdout, stderr, err := runCmd(
				testCtx, omnictlPath, httpEndpoint, key,
				"security", "vex",
				"--talos-version", clientconstants.DefaultTalosVersion,
			)
			require.NoErrorf(t, err, "stdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())

			// Always a JSON array of {version, vex}, one entry per version fetched - here, one.
			var results []struct {
				VEX json.RawMessage `json:"vex"`
			}
			require.NoError(t, json.Unmarshal(stdout.Bytes(), &results), "not a JSON array of VEX results: %s", stdout.String())
			require.Len(t, results, 1)
			require.NotEmpty(t, results[0].VEX)
		})
	}
}

// AssertUserCLI verifies user management cli commands.
func AssertUserCLI(testCtx context.Context, client *client.Client, omnictlPath, httpEndpoint string) TestFunc {
	return func(t *testing.T) {
		name := "test-" + uuid.NewString()

		key := createServiceAccount(testCtx, t, client, name, role.Admin)

		stdout, stderr, err := runCmd(testCtx, omnictlPath, httpEndpoint, key, "user", "create", "a@a.com", "--role", "Admin")
		require.NoErrorf(t, err, "failed to create user. stdout: %q | stderr: %q", stdout.String(), stderr.String())

		stdout, stderr, err = runCmd(testCtx, omnictlPath, httpEndpoint, key, "user", "list")
		require.NoErrorf(t, err, "failed to list users. stdout: %q | stderr: %q", stdout.String(), stderr.String())

		require.Contains(t, stdout.String(), "a@a.com")

		stdout, stderr, err = runCmd(testCtx, omnictlPath, httpEndpoint, key, "user", "set-role", "--role", "Reader", "a@a.com")
		require.NoErrorf(t, err, "failed to set role. stdout: %q | stderr: %q", stdout.String(), stderr.String())

		stdout, stderr, err = runCmd(testCtx, omnictlPath, httpEndpoint, key, "user", "delete", "a@a.com")
		require.NoErrorf(t, err, "failed to delete user. stdout: %q | stderr: %q", stdout.String(), stderr.String())

		stdout, stderr, err = runCmd(testCtx, omnictlPath, httpEndpoint, key, "user", "list")
		require.NoErrorf(t, err, "failed to list users. stdout: %q | stderr: %q", stdout.String(), stderr.String())

		require.NotContains(t, stdout.String(), "a@a.com")
	}
}

// specReplacement turns a value of the initial spec into the one of the changed spec, as old and new text in each spec format.
type specReplacement struct {
	pretty        [2]string
	defaultFormat [2]string
}

func (r specReplacement) oldAndNew(prettySpec, reverse bool) (string, string) {
	pair := r.defaultFormat
	if prettySpec {
		pair = r.pretty
	}

	if reverse {
		return pair[1], pair[0]
	}

	return pair[0], pair[1]
}

// AssertResourceSpecFormatsCLI changes resources with `omnictl apply` and `omnictl edit` in both spec formats,
// and checks that both formats store the same specs.
func AssertResourceSpecFormatsCLI(testCtx context.Context, client *client.Client, omnictlPath, httpEndpoint, talosVersion, kubernetesVersion string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 5*time.Minute)
		t.Cleanup(cancel)

		st := client.Omni().State()
		id := "spec-formats-" + uuid.NewString()

		sedPath, err := exec.LookPath("sed")
		require.NoError(t, err)

		shellPath, err := exec.LookPath("sh")
		require.NoError(t, err)

		cli := specFormatsCLI{
			omnictlPath:  omnictlPath,
			httpEndpoint: httpEndpoint,
			key:          createServiceAccount(ctx, t, client, "test-"+uuid.NewString(), role.Admin),
			sedPath:      sedPath,
			shellPath:    shellPath,
		}

		newCluster := func(workloadProxy bool, backupInterval time.Duration) resource.Resource {
			cluster := omni.NewCluster(id)
			cluster.TypedSpec().Value.TalosVersion = talosVersion
			cluster.TypedSpec().Value.KubernetesVersion = kubernetesVersion
			cluster.TypedSpec().Value.Features = &specs.ClusterSpec_Features{
				EnableWorkloadProxy: workloadProxy,
				Kubernetes:          specs.FeatureState_FEATURE_STATE_ENABLED,
			}
			cluster.TypedSpec().Value.BackupConfiguration = &specs.EtcdBackupConf{
				Interval: durationpb.New(backupInterval),
				Enabled:  true,
			}

			return cluster
		}

		newInstallationMediaConfig := func(
			arch specs.PlatformConfigSpec_Arch, kernelArgs, platform string, secureBoot bool,
			grpcTunnel specs.GrpcTunnelMode, env string, bootloader management.SchematicBootloader,
		) resource.Resource {
			config := omni.NewInstallationMediaConfig(id)
			config.TypedSpec().Value.Architecture = arch
			config.TypedSpec().Value.KernelArgs = kernelArgs
			config.TypedSpec().Value.Cloud = &specs.InstallationMediaConfigSpec_Cloud{Platform: platform}
			config.TypedSpec().Value.SecureBoot = secureBoot
			config.TypedSpec().Value.GrpcTunnel = grpcTunnel
			config.TypedSpec().Value.MachineLabels = map[string]string{"env": env}
			config.TypedSpec().Value.Bootloader = bootloader

			return config
		}

		newMachineClass := func(env string) resource.Resource {
			machineClass := omni.NewMachineClass(id)
			machineClass.TypedSpec().Value.MatchLabels = []string{"env=" + env}

			return machineClass
		}

		newMachineSet := func(maxParallelism uint32, deleteStrategy specs.MachineSetSpec_UpdateStrategy) resource.Resource {
			machineSet := omni.NewMachineSet(id + "-workers")
			machineSet.Metadata().Labels().Set(omni.LabelCluster, id)
			machineSet.Metadata().Labels().Set(omni.LabelWorkerRole, "")
			machineSet.TypedSpec().Value.UpdateStrategy = specs.MachineSetSpec_Rolling
			machineSet.TypedSpec().Value.UpdateStrategyConfig = &specs.MachineSetSpec_UpdateStrategyConfig{
				Rolling: &specs.MachineSetSpec_RollingUpdateStrategyConfig{MaxParallelism: maxParallelism},
			}
			machineSet.TypedSpec().Value.DeleteStrategy = deleteStrategy

			return machineSet
		}

		newEtcdManualBackup := func(backupAt time.Time) resource.Resource {
			backup := omni.NewEtcdManualBackup(id)
			backup.TypedSpec().Value.BackupAt = timestamppb.New(backupAt)

			return backup
		}

		// within the minute that the validation allows, the backup case runs right after the cluster case
		backupAt := time.Now().Add(30 * time.Second).Truncate(time.Second).UTC()
		backupAtText := func(at time.Time) string { return `backupAt: "` + at.Format(time.RFC3339) + `"` }

		parent := t

		for _, tt := range []struct {
			initial      resource.Resource
			changed      resource.Resource
			destroy      func(t *testing.T)
			cliType      string
			replacements []specReplacement
		}{
			{
				cliType: "clusters",
				initial: newCluster(true, time.Hour),
				changed: newCluster(false, 2*time.Hour),
				replacements: []specReplacement{
					{pretty: [2]string{"enableWorkloadProxy: true", "enableWorkloadProxy: false"}, defaultFormat: [2]string{"enableworkloadproxy: true", "enableworkloadproxy: false"}},
					{pretty: [2]string{"interval: 3600s", "interval: 7200s"}, defaultFormat: [2]string{"seconds: 3600", "seconds: 7200"}},
				},
				destroy: func(t *testing.T) { rtestutils.Destroy[*omni.Cluster](ctx, t, st, []string{id}) },
			},
			{
				cliType: "etcdmanualbackups",
				initial: newEtcdManualBackup(backupAt),
				changed: newEtcdManualBackup(backupAt.Add(20 * time.Second)),
				replacements: []specReplacement{
					{
						pretty:        [2]string{backupAtText(backupAt), backupAtText(backupAt.Add(20 * time.Second))},
						defaultFormat: [2]string{"seconds: " + strconv.FormatInt(backupAt.Unix(), 10), "seconds: " + strconv.FormatInt(backupAt.Add(20*time.Second).Unix(), 10)},
					},
				},
				destroy: func(t *testing.T) { rtestutils.Destroy[*omni.EtcdManualBackup](ctx, t, st, []string{id}) },
			},
			{
				cliType: "installationmediaconfigs",
				initial: newInstallationMediaConfig(specs.PlatformConfigSpec_AMD64, "console=ttyS0", "aws", true, specs.GrpcTunnelMode_DISABLED, "test", management.SchematicBootloader_BOOT_GRUB),
				changed: newInstallationMediaConfig(specs.PlatformConfigSpec_ARM64, "console=ttyS1", "gcp", false, specs.GrpcTunnelMode_ENABLED, "prod", management.SchematicBootloader_BOOT_SD),
				replacements: []specReplacement{
					{pretty: [2]string{"architecture: AMD64", "architecture: ARM64"}, defaultFormat: [2]string{"architecture: 1", "architecture: 2"}},
					{pretty: [2]string{"kernelArgs: console=ttyS0", "kernelArgs: console=ttyS1"}, defaultFormat: [2]string{"kernelargs: console=ttyS0", "kernelargs: console=ttyS1"}},
					{pretty: [2]string{"platform: aws", "platform: gcp"}, defaultFormat: [2]string{"platform: aws", "platform: gcp"}},
					{pretty: [2]string{"secureBoot: true", "secureBoot: false"}, defaultFormat: [2]string{"secureboot: true", "secureboot: false"}},
					{pretty: [2]string{"grpcTunnel: DISABLED", "grpcTunnel: ENABLED"}, defaultFormat: [2]string{"grpctunnel: 2", "grpctunnel: 1"}},
					{pretty: [2]string{"env: test", "env: prod"}, defaultFormat: [2]string{"env: test", "env: prod"}},
					{pretty: [2]string{"bootloader: BOOT_GRUB", "bootloader: BOOT_SD"}, defaultFormat: [2]string{"bootloader: 3", "bootloader: 2"}},
				},
				destroy: func(t *testing.T) { rtestutils.Destroy[*omni.InstallationMediaConfig](ctx, t, st, []string{id}) },
			},
			{
				cliType: "machineclasses",
				initial: newMachineClass("test"),
				changed: newMachineClass("prod"),
				replacements: []specReplacement{
					{pretty: [2]string{"- env=test", "- env=prod"}, defaultFormat: [2]string{"- env=test", "- env=prod"}},
				},
				destroy: func(t *testing.T) { rtestutils.Destroy[*omni.MachineClass](ctx, t, st, []string{id}) },
			},
			{
				cliType: "machinesets",
				initial: newMachineSet(2, specs.MachineSetSpec_Unset),
				changed: newMachineSet(3, specs.MachineSetSpec_Rolling),
				replacements: []specReplacement{
					{pretty: [2]string{"maxParallelism: 2", "maxParallelism: 3"}, defaultFormat: [2]string{"maxparallelism: 2", "maxparallelism: 3"}},
					{pretty: [2]string{"deleteStrategy: Unset", "deleteStrategy: Rolling"}, defaultFormat: [2]string{"deletestrategy: 0", "deletestrategy: 1"}},
				},
				destroy: func(t *testing.T) { rtestutils.Destroy[*omni.MachineSet](ctx, t, st, []string{id + "-workers"}) },
			},
		} {
			t.Run(tt.cliType, func(t *testing.T) {
				yamlRes, err := resource.MarshalYAML(tt.initial)
				require.NoError(t, err)

				initialYAML, err := yaml.Marshal(yamlRes)
				require.NoError(t, err)

				initialPath := filepath.Join(t.TempDir(), "initial.yaml")
				require.NoError(t, os.WriteFile(initialPath, initialYAML, 0o600))

				stdout, stderr, err := runCmd(ctx, cli.omnictlPath, cli.httpEndpoint, cli.key, "apply", "-f", initialPath)
				require.NoErrorf(t, err, "failed to create the resource. stdout: %q | stderr: %q", stdout.String(), stderr.String())

				// the cluster stays until the resources of the cluster are destroyed
				parent.Cleanup(func() { tt.destroy(parent) })

				assertStoredSpec(ctx, t, st, tt.initial, "create")

				for _, prettySpec := range []bool{true, false} {
					for _, useEdit := range []bool{false, true} {
						for _, reverse := range []bool{false, true} {
							want := tt.changed
							if reverse {
								want = tt.initial
							}

							step := fmt.Sprintf("pretty spec %t, edit %t, reverse %t", prettySpec, useEdit, reverse)

							cli.changeSpec(ctx, t, tt.cliType, tt.initial.Metadata().ID(), tt.replacements, prettySpec, useEdit, reverse, step)

							assertStoredSpec(ctx, t, st, want, step)
						}
					}
				}
			})
		}
	}
}

type specFormatsCLI struct {
	omnictlPath  string
	httpEndpoint string
	key          string
	sedPath      string
	shellPath    string
}

// changeSpec gets the resource in the selected spec format, then applies the replacements with `omnictl apply` or `omnictl edit`.
func (cli specFormatsCLI) changeSpec(ctx context.Context, t *testing.T, cliType, id string, replacements []specReplacement, prettySpec, useEdit, reverse bool, step string) {
	prettySpecFlag := "--pretty-spec=" + strconv.FormatBool(prettySpec)

	stdout, stderr, err := runCmd(ctx, cli.omnictlPath, cli.httpEndpoint, cli.key, "get", cliType, id, "-o", "yaml", prettySpecFlag)
	require.NoErrorf(t, err, "%s: failed to get the resource. stdout: %q | stderr: %q", step, stdout.String(), stderr.String())

	text := stdout.String()
	sedArgs := make([]string, 0, 2+2*len(replacements))
	sedArgs = append(sedArgs, cli.sedPath, "-i")

	for _, replacement := range replacements {
		oldText, newText := replacement.oldAndNew(prettySpec, reverse)

		require.Equalf(t, 1, strings.Count(text, oldText), "%s: %q must occur once in:\n%s", step, oldText, text)

		text = strings.Replace(text, oldText, newText, 1)
		sedArgs = append(sedArgs, "-e", "'s|"+oldText+"|"+newText+"|'")
	}

	if useEdit {
		stdout, stderr, err = runCmdWithEnv(ctx, []string{"OMNI_EDITOR=" + strings.Join(sedArgs, " "), "SHELL=" + cli.shellPath},
			cli.omnictlPath, cli.httpEndpoint, cli.key, "edit", cliType, id, prettySpecFlag)
	} else {
		path := filepath.Join(t.TempDir(), "changed.yaml")
		require.NoError(t, os.WriteFile(path, []byte(text), 0o600))

		stdout, stderr, err = runCmd(ctx, cli.omnictlPath, cli.httpEndpoint, cli.key, "apply", "-f", path, prettySpecFlag)
	}

	require.NoErrorf(t, err, "%s: failed to change the resource. stdout: %q | stderr: %q", step, stdout.String(), stderr.String())
}

func assertStoredSpec(ctx context.Context, t *testing.T, st state.State, want resource.Resource, step string) {
	got, err := st.Get(ctx, want.Metadata())
	require.NoError(t, err, step)

	wantJSON, err := json.Marshal(want.Spec())
	require.NoError(t, err)

	gotJSON, err := json.Marshal(got.Spec())
	require.NoError(t, err)

	require.JSONEq(t, string(wantJSON), string(gotJSON), step)
}
