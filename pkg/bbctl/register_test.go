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
	"strings"
	"testing"

	"maunium.net/go/mautrix/id"

	"github.com/beeper/bridge-manager/bridgeconfig"

	"go.mau.fi/mautrix-teams/pkg/teamsconfig"
)

// TestGeneratedConfigShape pins the Teams values bbctl stamps into the
// Beeper template: websocket transport, sqlite DB file name, !teams
// command prefix, Teams bot display name. A drift here silently points
// the bridge at a different DB or breaks command routing in Beeper.
func TestGeneratedConfigShape(t *testing.T) {
	params := bridgeconfig.Params{
		HungryAddress:      "https://matrix.beeper.com/_hungryserv/testuser",
		BeeperDomain:       baseDomain,
		Websocket:          true,
		AppserviceID:       "test-appservice",
		ASToken:            "as_test_token",
		HSToken:            "hs_test_token",
		BridgeName:         "sh-teams",
		Username:           "testuser",
		UserID:             id.NewUserID("testuser", baseDomain),
		ProvisioningSecret: "0123456789abcdef0123456789abcdef",
		BridgeV2Name: bridgeconfig.BridgeV2Name{
			CommandPrefix:    "!teams",
			DatabaseFileName: "mautrix-teams",
			BridgeTypeName:   "Microsoft Teams",
			BridgeTypeIcon:   "",
			DefaultPickleKey: "beeper",
		},
	}

	base, err := bridgeconfig.Generate("bridgev2", params)
	if err != nil {
		t.Fatalf("bridgeconfig.Generate: %v", err)
	}
	out := teamsconfig.WrapNetwork() + base

	for _, want := range []string{
		"command_prefix: '!teams'",
		"uri: file:mautrix-teams.db?_txlock=immediate",
		"websocket: true",
		"displayname: Microsoft Teams bridge bot",
		"network:",
		"displayname_template:",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("generated config missing %q", want)
		}
	}
	// The network block must be prepended: everything after it is the
	// framework template, so the network keys come first in the file.
	if strings.Index(out, "network:") > strings.Index(out, "bridge:") {
		t.Error("WrapNetwork output is not prepended before the base config")
	}
}
