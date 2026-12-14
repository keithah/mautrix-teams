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
	"fmt"
	"os"

	"github.com/urfave/cli/v2"

	"github.com/beeper/bridge-manager/api/beeperapi"
)

var deleteCommand = &cli.Command{
	Name:      "delete",
	Usage:     "Delete a bridge registration",
	ArgsUsage: "BRIDGE",
	Before:    requiresAuth,
	Action:    cmdDelete,
}

func cmdDelete(ctx *cli.Context) error {
	if ctx.NArg() == 0 {
		return fmt.Errorf("you must specify a bridge name")
	}
	bridge := ctx.Args().Get(0)

	envCfg := getEnvConfig(ctx)
	hungryClient := getHungryClient(ctx)

	if err := hungryClient.DeleteAppService(ctx.Context, bridge); err != nil {
		return fmt.Errorf("failed to delete appservice: %w", err)
	}

	if err := beeperapi.DeleteBridge(baseDomain, bridge, envCfg.AccessToken); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: failed to delete bridge from Beeper API: %v\n", err)
	}

	fmt.Printf("Bridge '%s' deleted\n", bridge)
	return nil
}
