// SPDX-License-Identifier: Apache-2.0
package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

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

		logPath := filepath.Join(config.GlobalPaths.StateDir, "debug.log")
		// The log file is intentionally never closed. The daemon runs until
		// a signal is received, at which point the OS reclaims the fd.
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
		if err != nil {
			return fmt.Errorf("open log file: %w", err)
		}

		logger := log.NewWithOptions(f, log.Options{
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
