// mautrix-teams - A Matrix-Microsoft Teams puppeting bridge.
// Adapted from corten-matrix's pkg/bbctl (Copyright (C) 2024 Ludvig Rhodin).
// Copyright (C) 2026 Sandwich
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.
package bbctl

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/urfave/cli/v2"

	"github.com/beeper/bridge-manager/api/beeperapi"
	"github.com/beeper/bridge-manager/api/hungryapi"
)

const baseDomain = "beeper.com"

type contextKey int

const (
	contextKeyConfig contextKey = iota
	contextKeyEnvConfig
	contextKeyHungryClient
)

func getConfig(ctx *cli.Context) *Config {
	return ctx.Context.Value(contextKeyConfig).(*Config)
}

func getEnvConfig(ctx *cli.Context) *EnvConfig {
	return ctx.Context.Value(contextKeyEnvConfig).(*EnvConfig)
}

func getHungryClient(ctx *cli.Context) *hungryapi.Client {
	val := ctx.Context.Value(contextKeyHungryClient)
	if val == nil {
		return nil
	}
	return val.(*hungryapi.Client)
}

func getConfigPath() string {
	baseDir, _ := os.UserConfigDir()
	return filepath.Join(baseDir, "bbctl", "config.json")
}

func prepareApp(ctx *cli.Context) error {
	cfg, err := loadConfig(ctx.String("config"))
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}
	envCfg := cfg.Environments.Get("prod")
	newCtx := context.WithValue(ctx.Context, contextKeyConfig, cfg)
	newCtx = context.WithValue(newCtx, contextKeyEnvConfig, envCfg)
	if envCfg.HasCredentials() {
		if envCfg.Username == "" {
			fmt.Fprintf(os.Stderr, "Fetching whoami to fill missing username...\n")
			for attempt := 0; attempt < 5; attempt++ {
				if attempt > 0 {
					fmt.Fprintf(os.Stderr, "  Retrying (%d/5)...\n", attempt+1)
					time.Sleep(time.Duration(attempt) * 2 * time.Second)
				}
				resp, whoamiErr := beeperapi.Whoami(baseDomain, envCfg.AccessToken)
				if whoamiErr != nil {
					return fmt.Errorf("failed to get whoami: %w", whoamiErr)
				}
				envCfg.Username = resp.UserInfo.Username
				envCfg.ClusterID = resp.UserInfo.BridgeClusterID
				if envCfg.Username != "" {
					break
				}
			}
			if envCfg.Username != "" {
				if saveErr := cfg.Save(); saveErr != nil {
					fmt.Fprintf(os.Stderr, "Warning: failed to save config: %v\n", saveErr)
				}
			} else {
				fmt.Fprintf(os.Stderr, "Warning: Beeper API returned empty username\n")
			}
		}
		hungryClient := hungryapi.NewClient(baseDomain, envCfg.Username, envCfg.AccessToken)
		newCtx = context.WithValue(newCtx, contextKeyHungryClient, hungryClient)
	}
	ctx.Context = newCtx
	return nil
}

func requiresAuth(ctx *cli.Context) error {
	if err := prepareApp(ctx); err != nil {
		return err
	}
	if !getEnvConfig(ctx).HasCredentials() {
		return fmt.Errorf("you are not logged in — run 'bbctl login' first")
	}
	return nil
}

func Run(args []string) {
	app := &cli.App{
		Name:    "bbctl",
		Usage:   "Manage self-hosted Beeper bridges",
		Version: "0.1.0",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:  "config",
				Usage: "Path to config file",
				Value: getConfigPath(),
			},
		},
		Commands: []*cli.Command{
			loginCommand,
			logoutCommand,
			whoamiCommand,
			configCommand,
			stopCommand,
			deleteCommand,
		},
	}
	if err := app.Run(args); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}
