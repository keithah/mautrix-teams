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
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.
package connector

import (
	"context"
	"strings"
	"testing"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"

	"go.mau.fi/mautrix-teams/pkg/msteams"
)

func TestFormatCallNoticeNamesStarter(t *testing.T) {
	start := &msteams.Message{MessageType: "ThreadActivity/CallStarted"}
	if plain, _ := formatCallNotice(start, "Alice Example"); plain != "📞 Call started by Alice Example" {
		t.Errorf("start notice = %q", plain)
	}
	if plain, _ := formatCallNotice(start, ""); plain != "📞 Call started" {
		t.Errorf("unnamed start notice = %q", plain)
	}
	end := &msteams.Message{MessageType: "ThreadActivity/CallEnded"}
	if plain, _ := formatCallNotice(end, "Alice Example"); plain != "📞 Call ended (started by Alice Example)" {
		t.Errorf("end notice = %q", plain)
	}
	endedEvent := &msteams.Message{MessageType: "Event/Call", Content: "<ended/>"}
	if plain, _ := formatCallNotice(endedEvent, "Alice Example"); plain != "📞 Call ended (started by Alice Example)" {
		t.Errorf("ended Event/Call notice = %q", plain)
	}
	withLink := &msteams.Message{MessageType: "ThreadActivity/CallStarted", Content: "https://teams.microsoft.com/l/meet/abc"}
	plain, htmlBody := formatCallNotice(withLink, "A<B Example")
	if plain != "📞 Call started by A<B Example - join: https://teams.microsoft.com/l/meet/abc" {
		t.Errorf("join-link notice = %q", plain)
	}
	if want := "Call started by A&lt;B Example"; !strings.Contains(htmlBody, want) {
		t.Errorf("join-link HTML = %q, want it to contain %q", htmlBody, want)
	}
}

func TestStarterForPrefersInitiatorOverOrganizerAndSender(t *testing.T) {
	nameOf := func(mri string) string { return "name:" + mri }
	live := &msteams.LiveMeeting{Initiator: "8:orgid:starter", OrganizerID: "8:orgid:organizer"}
	cached := meetingStarter{MRI: "8:orgid:starter", Name: "Cached Starter"}
	if got := starterFor(live, cached, true, "8:orgid:sender", nameOf); got != "name:8:orgid:starter" {
		t.Errorf("live initiator = %q", got)
	}
	if got := starterFor(nil, cached, true, "8:orgid:sender", nameOf); got != "Cached Starter" {
		t.Errorf("cached starter on end = %q", got)
	}
	if got := starterFor(nil, meetingStarter{}, false, "8:orgid:sender", nameOf); got != "name:8:orgid:sender" {
		t.Errorf("sender fallback = %q", got)
	}
}

func TestOwnDisplayNameSkipsCacheAndFetch(t *testing.T) {
	tc := &TeamsClient{
		UserMRI:   "8:orgid:self",
		UserLogin: &bridgev2.UserLogin{UserLogin: &database.UserLogin{Metadata: &UserLoginMetadata{DisplayName: "Keith Herrington"}}},
	}
	// Client is nil: the self branch must resolve without touching it.
	if got := tc.displayNameFor(context.Background(), "8:orgid:self"); got != "Keith Herrington" {
		t.Errorf("own display name = %q", got)
	}
	if got := tc.starterDisplayName("8:orgid:self"); got != "Keith Herrington" {
		t.Errorf("own starter name = %q", got)
	}
}

func TestObserverLabelMarksOrganizer(t *testing.T) {
	tc := &TeamsClient{}
	p := msteams.Participant{MRI: "8:orgid:org", DisplayName: "Sam"}
	if got := tc.observerLabel(p, "8:orgid:org"); got != "Sam (organizer)" {
		t.Errorf("organizer label = %q", got)
	}
	if got := tc.observerLabel(p, "8:orgid:other"); got != "Sam" {
		t.Errorf("participant label = %q", got)
	}
}

func TestRosterDiffReportsJoinsAndLeaves(t *testing.T) {
	prev := map[string]msteams.Participant{
		"8:orgid:a": {MRI: "8:orgid:a"},
		"8:orgid:b": {MRI: "8:orgid:b"},
	}
	curr := map[string]msteams.Participant{
		"8:orgid:a": {MRI: "8:orgid:a"},
		"8:orgid:c": {MRI: "8:orgid:c"},
	}
	joined, left := rosterDiff(prev, curr)
	if len(joined) != 1 || joined[0].MRI != "8:orgid:c" {
		t.Errorf("joined = %+v", joined)
	}
	if len(left) != 1 || left[0].MRI != "8:orgid:b" {
		t.Errorf("left = %+v", left)
	}
}
