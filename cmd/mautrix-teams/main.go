// mautrix-teams - A Matrix-Microsoft Teams puppeting bridge.
// Copyright (C) 2024 Tulir Asokan (mautrix-slack)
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
package main

import (
	"context"
	"fmt"
	"os"

	"maunium.net/go/mautrix/bridgev2/matrix/mxmain"
	"maunium.net/go/mautrix/bridgev2/networkid"

	"go.mau.fi/mautrix-teams/pkg/bbctl"
	"go.mau.fi/mautrix-teams/pkg/connector"
)

var (
	Tag       = "unknown"
	Commit    = "unknown"
	BuildTime = "unknown"
)

var c = &connector.TeamsConnector{}
var m = mxmain.BridgeMain{
	Name:        "mautrix-teams",
	Description: "A Matrix-Microsoft Teams puppeting bridge",
	URL:         "https://github.com/YourSandwich/mautrix-teams",
	Version:     "33.0",
	Connector:   c,
}

func main() {
	m.InitVersion(Tag, Commit, BuildTime)
	// `mautrix-teams bbctl …` manages the Beeper self-hosted registration
	// (embedded copy of bbctl, shared ~/.config/bbctl/config.json creds).
	if len(os.Args) > 1 && os.Args[1] == "bbctl" {
		bbctl.Run(append([]string{"bbctl"}, os.Args[2:]...))
		return
	}
	// `mautrix-teams run-once <loginID> -c config.yaml` runs one bounded
	// background sync for bridge-manager hosted mode, then exits.
	if len(os.Args) > 1 && os.Args[1] == "run-once" {
		runOnce(os.Args[2:])
		return
	}
	m.Run()
}

func runOnce(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: mautrix-teams run-once <loginID> [-c config.yaml]")
		os.Exit(2)
	}
	loginID := args[0]
	// mxmain flags (-c etc.) are parsed by PreInit from os.Args; keep the
	// login ID out of flag parsing by moving it to the end. Go's flag
	// package stops at the first non-flag arg, so appending the ID last
	// keeps -c parsing intact.
	os.Args = append([]string{os.Args[0]}, args[1:]...)
	os.Args = append(os.Args, loginID)
	m.PreInit()
	m.Init()
	err := m.Bridge.RunOnce(context.Background(), networkid.UserLoginID(loginID), nil)
	m.Stop()
	if err != nil {
		fmt.Fprintf(os.Stderr, "run-once failed: %v\n", err)
		os.Exit(1)
	}
}
