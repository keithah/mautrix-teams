// mautrix-teams - A Matrix-Microsoft Teams puppeting bridge.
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

// Package teamsconfig holds the Teams network config template as the single
// source of truth shared by the bridge connector (pkg/connector) and the
// Beeper registration tool (pkg/bbctl).
//
// It deliberately has no dependency on pkg/connector, so pkg/bbctl can
// import it without linking the connector (LiveKit/pion calls stack). The
// WrapNetwork helper mirrors corten-matrix's pkg/imconfig, itself copied
// from upstream bridge-manager usage.
package teamsconfig

import (
	_ "embed"
	"strings"
)

// NetworkExampleConfig is the documented default for the bridge's `network`
// config section, with keys at column 0 (i.e. NOT yet nested under a
// top-level `network:` key). pkg/connector embeds this verbatim as its
// example config; the bridgev2 framework nests it under `network:` itself.
//
//go:embed example-config.yaml
var NetworkExampleConfig string

// WrapNetwork returns NetworkExampleConfig nested under a top-level `network:`
// key. It is byte-for-byte identical to the wrapping the bridgev2 framework
// applies in its own makeFullExampleConfig — a "# Network-specific config
// options" header, then `network:`, then every line (blank lines included)
// indented four spaces, then a trailing blank line. pkg/bbctl prepends this
// to the Beeper base config so a freshly registered Beeper bridge and a
// self-hosted bridge carry an identical network block. Keep this loop in
// lockstep with mxmain.makeFullExampleConfig.
func WrapNetwork() string {
	var buf strings.Builder
	buf.WriteString("# Network-specific config options\n")
	buf.WriteString("network:\n")
	for _, line := range strings.Split(NetworkExampleConfig, "\n") {
		buf.WriteString("    ")
		buf.WriteString(line)
		buf.WriteByte('\n')
	}
	buf.WriteByte('\n')
	return buf.String()
}
