// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package omnictl

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/siderolabs/talos/pkg/machinery/constants"
	"github.com/spf13/cobra"

	"github.com/siderolabs/omni/client/internal/safeout"
	"github.com/siderolabs/omni/client/pkg/compression"
	"github.com/siderolabs/omni/client/pkg/omnictl/config"
	"github.com/siderolabs/omni/client/pkg/omnictl/internal/access"
)

const prettySpecEnvVar = "OMNI_PRETTY_SPEC"

var prettySpecFlag bool

// RootCmd represents the base command when called without any subcommands.
var RootCmd = &cobra.Command{
	Use:               "omnictl",
	Short:             "A CLI for accessing Omni API.",
	Long:              ``,
	SilenceUsage:      true,
	DisableAutoGenTag: true,
	PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
		if err := loadPrettySpecEnv(cmd); err != nil {
			return err
		}

		return compression.InitConfig(true)
	},
}

// Execute runs the root command.
//
// It releases a partial UTF-8 sequence held back by the last filtered write, which is lost
// when the root command is executed directly.
func Execute() error {
	defer safeout.Flush() //nolint:errcheck

	return RootCmd.Execute()
}

func init() {
	// cobra's own writers, so that anything printed through cmd.Print, cmd.PrintErr or
	// cmd.OutOrStdout is filtered too, including the error message cobra prints on failure.
	RootCmd.SetOut(safeout.Stdout())
	RootCmd.SetErr(safeout.Stderr())

	RootCmd.PersistentFlags().StringVar(&access.CmdFlags.Omniconfig, "omniconfig", "",
		fmt.Sprintf(
			"The path to the omni configuration file. Defaults to '%s' env variable if set, otherwise '%s'. "+
				"'%s' is Deprecated and only used as a last resort for reading existing configuration file.",
			config.OmniConfigEnvVar,
			filepath.Join("$HOME", constants.TalosDir, config.OmniRelativePath),
			filepath.Join("$XDG_CONFIG_HOME", config.OmniRelativePath),
		))
	RootCmd.PersistentFlags().StringVar(&access.CmdFlags.Context, "context", "",
		"The context to be used. Defaults to the selected context in the omniconfig file.")
	RootCmd.PersistentFlags().BoolVar(&access.CmdFlags.InsecureSkipTLSVerify, "insecure-skip-tls-verify", false,
		"Skip TLS verification for the Omni GRPC and HTTP API endpoints.")
	RootCmd.PersistentFlags().StringVar(
		&access.CmdFlags.SideroV1KeysDir,
		"siderov1-keys-dir",
		"",
		fmt.Sprintf(
			"The path to the SideroV1 auth PGP keys directory. Defaults to '%s' env variable if set, otherwise '%s'.",
			constants.SideroV1KeysDirEnvVar,
			filepath.Join("$HOME", constants.TalosDir, constants.SideroV1KeysDir),
		),
	)
}

func addPrettySpecFlag(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&prettySpecFlag, "pretty-spec", false,
		fmt.Sprintf("Show and read resource specs with camelCase keys, enum names and readable durations and timestamps. Defaults to '%s' env variable if set.", prettySpecEnvVar))
}

func loadPrettySpecEnv(cmd *cobra.Command) error {
	flag := cmd.Flags().Lookup("pretty-spec")
	if flag == nil || flag.Changed {
		return nil
	}

	value := os.Getenv(prettySpecEnvVar)
	if value == "" {
		return nil
	}

	prettySpec, err := strconv.ParseBool(value)
	if err != nil {
		return fmt.Errorf("invalid %s value %q: %w", prettySpecEnvVar, value, err)
	}

	prettySpecFlag = prettySpec

	return nil
}
