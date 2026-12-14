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
package teamsconfig

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// TestNetworkExampleIsValidYAML guards the embedded template itself: a
// malformed example would brick every freshly generated config.
func TestNetworkExampleIsValidYAML(t *testing.T) {
	var m map[string]any
	if err := yaml.Unmarshal([]byte(NetworkExampleConfig), &m); err != nil {
		t.Fatalf("NetworkExampleConfig is not valid YAML: %v", err)
	}
	if len(m) == 0 {
		t.Fatal("NetworkExampleConfig parsed to zero keys")
	}
}

// TestWrapNetworkParsesAndPreservesKeys is the anti-drift guard: whatever the
// bbctl path emits must (a) parse as valid YAML and (b) expose exactly the
// same key set the bridge sees, nested under `network:`.
func TestWrapNetworkParsesAndPreservesKeys(t *testing.T) {
	var flat map[string]any
	if err := yaml.Unmarshal([]byte(NetworkExampleConfig), &flat); err != nil {
		t.Fatalf("flat example invalid: %v", err)
	}

	var wrapped struct {
		Network map[string]any `yaml:"network"`
	}
	if err := yaml.Unmarshal([]byte(WrapNetwork()), &wrapped); err != nil {
		t.Fatalf("WrapNetwork output is not valid YAML: %v", err)
	}
	if wrapped.Network == nil {
		t.Fatal("WrapNetwork output has no top-level `network:` key")
	}

	if len(wrapped.Network) != len(flat) {
		t.Fatalf("key count drift: flat has %d keys, wrapped network has %d", len(flat), len(wrapped.Network))
	}
	for k := range flat {
		if _, ok := wrapped.Network[k]; !ok {
			t.Errorf("key %q present in flat example but missing after WrapNetwork", k)
		}
	}
}
