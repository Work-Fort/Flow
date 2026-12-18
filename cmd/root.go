// SPDX-License-Identifier: Apache-2.0
package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/charmbracelet/log"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	adminCmd "github.com/Work-Fort/Flow/cmd/admin"
	auditCmd "github.com/Work-Fort/Flow/cmd/audit"
	cliCmd "github.com/Work-Fort/Flow/cmd/cli"
	daemonCmd "github.com/Work-Fort/Flow/cmd/daemon"
	mcpBridgeCmd "github.com/Work-Fort/Flow/cmd/mcpbridge"
	policyCmd "github.com/Work-Fort/Flow/cmd/policy"
	skillsCmd "github.com/Work-Fort/Flow/cmd/skills"
	"github.com/Work-Fort/Flow/internal/config"
)

// Version is set at build time via ldflags.
var Version string

var rootCmd = &cobra.Command{
	Use:   "flow",
	Short: "Flow workflow engine daemon",
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		if err := config.InitDirs(); err != nil {
			return err
		}
		if err := config.LoadConfig(); err != nil {
			return err
		}

		output, err := resolveLogOutput(viper.GetString("log-output"), isDaemonCmd(cmd))
		if err != nil {
			return err
		}

		ll := viper.GetString("log-level")
		if ll == "disabled" {
			log.SetOutput(io.Discard)
			return nil
		}

		var level log.Level
		switch ll {
		case "debug":
			level = log.DebugLevel
		case "info":
			level = log.InfoLevel
		case "warn":
			level = log.WarnLevel
		case "error":
			level = log.ErrorLevel
		default:
			level = log.DebugLevel
		}

		w, err := openLogWriter(output, config.GlobalPaths.StateDir, os.Stderr)
		if err != nil {
			return err
		}

		logger := log.NewWithOptions(w, log.Options{
			ReportTimestamp: true,
			TimeFormat:      "2006-01-02T15:04:05.000Z07:00",
			Level:           level,
			ReportCaller:    true,
			Formatter:       log.JSONFormatter,
		})
		log.SetDefault(logger)

		return nil
	},
}

// isDaemonCmd reports whether cmd is the top-level "flow daemon" command.
func isDaemonCmd(cmd *cobra.Command) bool {
	p := cmd.Parent()
	return cmd.Name() == "daemon" && p != nil && !p.HasParent()
}

func Execute() {
	if err := rootCmd.Execute(); err != nil {
		code := 1
		var exit interface{ ExitCode() int }
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		}
		if msg := err.Error(); msg != "" {
			fmt.Fprintf(os.Stderr, "Error: %s\n", msg)
		}
		os.Exit(code)
	}
}

func init() {
	config.InitViper()

	rootCmd.PersistentFlags().StringP("log-level", "l", "debug",
		"Log level: disabled, debug, info, warn, error")
	rootCmd.PersistentFlags().String("log-output", "auto",
		"Log output: auto (stderr for daemon, file otherwise), stderr, file ($XDG_STATE_HOME/flow/debug.log), both")

	if err := config.BindFlags(rootCmd.PersistentFlags()); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %s\n", err)
		os.Exit(1)
	}

	if Version != "" {
		rootCmd.Version = Version
		config.BuildVersion = Version
	} else {
		rootCmd.Version = "dev"
	}
	rootCmd.SilenceUsage = true
	rootCmd.SilenceErrors = true

	rootCmd.AddCommand(adminCmd.NewCmd())
	rootCmd.AddCommand(auditCmd.NewCmd())
	rootCmd.AddCommand(daemonCmd.NewCmd())
	rootCmd.AddCommand(mcpBridgeCmd.NewCmd())
	rootCmd.AddCommand(policyCmd.NewCmd())
	rootCmd.AddCommand(skillsCmd.NewCmd())
	for _, c := range cliCmd.Commands() {
		rootCmd.AddCommand(c)
	}
}
