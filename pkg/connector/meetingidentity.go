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
	"time"

	"github.com/rs/zerolog"

	"go.mau.fi/mautrix-teams/pkg/msteams"
)

// meetingStarter is who started the meeting currently live in a thread, as
// the thread's liveMeeting blob reports it. The organizer named next to it
// scheduled the meeting and usually did not press start.
type meetingStarter struct {
	MRI       string
	Name      string
	Organizer string
}

// recentCallWindow bounds which call messages may fetch the thread's live
// state: live events arrive seconds after the call changes, while backfilled
// history would fetch today's state for a years-old notice.
const recentCallWindow = 10 * time.Minute

func (t *TeamsClient) starterDisplayName(mri string) string {
	if mri == t.UserMRI {
		return t.displayName()
	}
	if name := t.Client.CachedDisplayName(mri); name != "" {
		return name
	}
	return stripMRIPrefix(mri)
}

// displayNameFor resolves a display name for a notice, fetching the
// person's profile on a cache miss instead of falling back to their raw
// MRI (an object ID nobody recognizes).
func (t *TeamsClient) displayNameFor(ctx context.Context, mri string) string {
	if mri == t.UserMRI {
		return t.displayName()
	}
	if name := t.Client.CachedDisplayName(mri); name != "" {
		return name
	}
	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	user, err := t.Client.GetUser(fetchCtx, mri)
	cancel()
	if err == nil && user != nil && user.DisplayName != "" {
		t.Client.CacheDisplayName(mri, user.DisplayName)
		return user.DisplayName
	}
	return stripMRIPrefix(mri)
}

func (t *TeamsClient) cacheStarter(threadID string, starter meetingStarter) {
	t.meetingInitLock.Lock()
	defer t.meetingInitLock.Unlock()
	if t.meetingInitiators == nil {
		t.meetingInitiators = map[string]meetingStarter{}
	}
	t.meetingInitiators[threadID] = starter
}

func (t *TeamsClient) cachedStarter(threadID string) (meetingStarter, bool) {
	t.meetingInitLock.Lock()
	defer t.meetingInitLock.Unlock()
	starter, ok := t.meetingInitiators[threadID]
	return starter, ok
}

func (t *TeamsClient) dropStarter(threadID string) {
	t.meetingInitLock.Lock()
	defer t.meetingInitLock.Unlock()
	delete(t.meetingInitiators, threadID)
}

// cacheLiveMeetings remembers the initiator of every live meeting in a chat
// sync, so a call notice can name them even when the Element Call path that
// normally tracks live meetings is turned off. This is passive: it reads
// the thread state the sync already fetched and never joins a meeting.
func (t *TeamsClient) cacheLiveMeetings(ctx context.Context, chats []msteams.Chat) {
	for i := range chats {
		live := chats[i].LiveMeeting
		if live == nil {
			if chats[i].Meeting != nil {
				// A meeting chat a sync no longer reports live has ended
				// (or never started): its cached starter has nothing
				// left to describe.
				t.dropStarter(chats[i].ID)
			}
			continue
		}
		if live.Initiator != "" {
			t.cacheStarter(chats[i].ID, meetingStarter{
				MRI: live.Initiator, Name: t.displayNameFor(ctx, live.Initiator), Organizer: live.OrganizerID,
			})
		}
		if live.RawState != "" {
			zerolog.Ctx(ctx).Debug().Str("thread", chats[i].ID).Str("initiator", live.Initiator).
				Str("organizer", live.OrganizerID).Str("live_state_raw", live.RawState).
				Msg("Live meeting state at sync")
		}
		t.startLiveStatePoller(ctx, chats[i].ID, live.RawState)
	}
}

// livePollDuration and livePollInterval bound the passive polling of a
// started meeting's thread state: the join window in the Teams client
// shows who has joined before joining, so the thread state it reads may
// change as people arrive. Polling is a plain GET on the conversation —
// it creates no call conversation and the user does not appear in the
// meeting. Every distinct raw state is logged, so one live capture shows
// whether the blob carries join information at all.
const (
	livePollDuration = 10 * time.Minute
	livePollInterval = 30 * time.Second
)

func (t *TeamsClient) startLiveStatePoller(ctx context.Context, threadID string, initialRaw string) {
	t.meetingInitLock.Lock()
	if t.meetingPolls == nil {
		t.meetingPolls = map[string]context.CancelFunc{}
	}
	if _, ok := t.meetingPolls[threadID]; ok {
		t.meetingInitLock.Unlock()
		return
	}
	pollCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), livePollDuration)
	t.meetingPolls[threadID] = cancel
	t.meetingInitLock.Unlock()
	go func() {
		defer func() {
			cancel()
			t.meetingInitLock.Lock()
			delete(t.meetingPolls, threadID)
			t.meetingInitLock.Unlock()
		}()
		log := zerolog.Ctx(ctx).With().Str("thread", threadID).Logger()
		log.Info().Msg("Polling live meeting state passively (GET only, no join)")
		prev := initialRaw
		prevInCall := map[string]bool{}
		pollOnce := func() bool {
			fetchCtx, fetchCancel := context.WithTimeout(pollCtx, 15*time.Second)
			chat, err := t.Client.GetChat(fetchCtx, threadID)
			fetchCancel()
			if err != nil {
				log.Debug().Err(err).Msg("Live meeting state poll failed")
				return true
			}
			if chat == nil || chat.LiveMeeting == nil {
				log.Info().Msg("Meeting no longer live while polling its state")
				return false
			}
			raw := chat.LiveMeeting.RawState
			if raw != prev {
				log.Info().Str("prev_raw", prev).Str("raw", raw).Msg("Live meeting state changed while polling")
				prev = raw
			} else {
				log.Debug().Str("raw", raw).Msg("Live meeting state polled, unchanged")
			}
			// Presence tells us who is in a call; the invitees are the
			// meeting chat's members, so an InAMeeting activity during a
			// live meeting is the join signal the join window shows.
			var mris []string
			for _, m := range chat.Members {
				if m.MRI != t.UserMRI && strings.HasPrefix(m.MRI, "8:orgid:") {
					mris = append(mris, m.MRI)
				}
			}
			presCtx, presCancel := context.WithTimeout(pollCtx, 15*time.Second)
			pres, err := t.Client.GetPresence(presCtx, mris)
			presCancel()
			if err != nil {
				log.Debug().Err(err).Msg("Live meeting presence poll failed")
				return true
			}
			inCall := map[string]bool{}
			for mri, p := range pres {
				switch p.Activity {
				case "InAMeeting", "InAConferenceCall", "InACall", "Presenting":
					inCall[mri] = true
				}
			}
			for mri := range inCall {
				if !prevInCall[mri] {
					log.Info().Str("mri", mri).Str("name", t.displayNameFor(ctx, mri)).Msg("Presence says a meeting attendee is in a call")
				}
			}
			for mri := range prevInCall {
				if !inCall[mri] {
					log.Info().Str("mri", mri).Str("name", t.displayNameFor(ctx, mri)).Msg("Presence says a meeting attendee left their call")
				}
			}
			prevInCall = inCall
			return true
		}
		if !pollOnce() {
			return
		}
		ticker := time.NewTicker(livePollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-pollCtx.Done():
				log.Debug().Msg("Live meeting state polling finished")
				return
			case <-ticker.C:
			}
			if !pollOnce() {
				return
			}
		}
	}()
}

func (t *TeamsClient) stopLiveStatePoller(threadID string) {
	t.meetingInitLock.Lock()
	cancel := t.meetingPolls[threadID]
	t.meetingInitLock.Unlock()
	if cancel != nil {
		cancel()
	}
}

// starterFor decides whose name a call notice carries. A live meeting's
// initiator wins; the cached starter covers the end notice, after the live
// state is gone; the system message's sender is the last resort. nameOf
// resolves an MRI to a display name.
func starterFor(live *msteams.LiveMeeting, cached meetingStarter, cachedOK bool, fromMRI string, nameOf func(string) string) string {
	if live != nil && live.Initiator != "" {
		return nameOf(live.Initiator)
	}
	if cachedOK && cached.Name != "" {
		return cached.Name
	}
	if fromMRI != "" {
		return nameOf(fromMRI)
	}
	return ""
}

func callMessageEnded(msg *msteams.Message) bool {
	switch msg.MessageType {
	case "ThreadActivity/CallEnded":
		return true
	case "Event/Call", "RichText/Media_Call":
		return strings.Contains(msg.Content, "<ended/>") || strings.Contains(msg.Content, "callEnded")
	}
	return false
}

// observeCallMessage names who started the call a system message reports,
// logging every candidate identity so one capture settles which field Teams
// populates with the real starter. It returns "" for call logs, which name
// their other side themselves.
func (t *TeamsClient) observeCallMessage(ctx context.Context, msg *msteams.Message) string {
	if msg.CallLog != nil || !isCallMessageType(msg.MessageType) {
		return ""
	}
	if time.Since(msg.Created) >= recentCallWindow {
		// Backfilled history: today's live state and cached starter say
		// nothing about a call from back then.
		return ""
	}
	ended := callMessageEnded(msg)
	var live *msteams.LiveMeeting
	if !ended && strings.HasSuffix(msg.ThreadID, "@thread.v2") {
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		chat, err := t.Client.GetChat(fetchCtx, msg.ThreadID)
		cancel()
		if err != nil {
			zerolog.Ctx(ctx).Warn().Err(err).Str("thread", msg.ThreadID).Msg("Failed to read starter of a started call")
		} else if chat != nil {
			live = chat.LiveMeeting
		}
	}
	cached, cachedOK := t.cachedStarter(msg.ThreadID)
	if live != nil && live.Initiator != "" {
		cached = meetingStarter{
			MRI: live.Initiator, Name: t.displayNameFor(ctx, live.Initiator), Organizer: live.OrganizerID,
		}
		cachedOK = true
		t.cacheStarter(msg.ThreadID, cached)
	}
	name := starterFor(live, cached, cachedOK, msg.From, func(mri string) string { return t.displayNameFor(ctx, mri) })
	if ended && !cachedOK && live == nil {
		// A second end notice for a call whose starter was already
		// cleared: the sender is whoever hung up last, not the starter.
		name = ""
	}
	zerolog.Ctx(ctx).Info().
		Str("thread", msg.ThreadID).Str("message_type", msg.MessageType).Bool("ended", ended).
		Str("from", msg.From).Str("initiator", cached.MRI).Str("organizer", cached.Organizer).
		Str("starter_name", name).Msg("Call message identity")
	if ended {
		t.dropStarter(msg.ThreadID)
		t.stopLiveStatePoller(msg.ThreadID)
	} else if live != nil {
		t.startLiveStatePoller(ctx, msg.ThreadID, live.RawState)
	}
	return name
}
