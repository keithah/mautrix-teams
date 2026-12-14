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
package connector

import (
	"context"
	"fmt"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/status"
)

// ConnectBackground implements bridgev2.BackgroundSyncingNetworkAPI for
// bridge-manager hosted mode: one bounded sync (connect, enumerate chats,
// queue resyncs) and then disconnect. Unlike Connect it never enters the
// unbounded reconnect loop and it honours ctx cancellation, so RunOnce
// can shut the process down cleanly. Params are unused: Trouter is a
// persistent websocket transport and the manager already knows the login.
func (t *TeamsClient) ConnectBackground(ctx context.Context, _ *bridgev2.ConnectBackgroundParams) error {
	if t.Client == nil {
		t.UserLogin.BridgeState.Send(status.BridgeState{
			StateEvent: status.StateBadCredentials,
			Error:      "msteams-not-logged-in",
		})
		return fmt.Errorf("not logged in")
	}
	ctx = t.UserLogin.Log.WithContext(ctx)
	log := zerolog.Ctx(ctx)
	err := t.storingTokens(t.Client.Connect)(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Background mode gets one attempt; the hosted manager retries by
		// re-invoking the binary. Report state so Beeper shows the failure.
		t.UserLogin.BridgeState.Send(status.BridgeState{
			StateEvent: status.StateUnknownError,
			Error:      "msteams-connect-error",
			Message:    err.Error(),
		})
		return fmt.Errorf("connect: %w", err)
	}
	t.persistTokens(ctx)
	t.UserLogin.BridgeState.Send(status.BridgeState{StateEvent: status.StateConnected})
	// syncChats queues ChatResync events onto the portal loops; those run
	// asynchronously in the framework. Await the enumeration itself here;
	// portal event draining is bounded by RunOnce's stop timeout.
	t.syncChats(ctx)
	t.persistTokens(ctx)
	log.Info().Msg("Background sync complete")
	t.Disconnect()
	return nil
}

var _ bridgev2.BackgroundSyncingNetworkAPI = (*TeamsClient)(nil)
