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
	"fmt"
	"slices"
	"strings"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/rs/zerolog"

	"go.mau.fi/mautrix-teams/pkg/msteams"
	"go.mau.fi/mautrix-teams/pkg/teamsid"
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
		meeting := chats[i].Meeting
		if live == nil {
			if meeting != nil {
				// A meeting chat a sync no longer reports live has ended
				// (or never started): its observer and cached starter have
				// nothing left to describe.
				t.dropStarter(chats[i].ID)
				t.stopMeetingObserver(chats[i].ID)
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
		if meeting == nil && strings.HasSuffix(chats[i].ID, "@thread.v2") {
			// The conversations list may omit the meeting property; read
			// the full thread so every live meeting gets its roster watch.
			fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			chat, err := t.Client.GetChat(fetchCtx, chats[i].ID)
			cancel()
			if err != nil {
				zerolog.Ctx(ctx).Warn().Err(err).Str("thread", chats[i].ID).Msg("Failed to read a live meeting's meeting info")
			} else if chat != nil {
				meeting = chat.Meeting
			}
		}
		if meeting != nil {
			t.startMeetingObserver(ctx, chats[i].ID, *meeting)
		}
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
	var meeting *msteams.MeetingRef
	if !ended && strings.HasSuffix(msg.ThreadID, "@thread.v2") {
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		chat, err := t.Client.GetChat(fetchCtx, msg.ThreadID)
		cancel()
		if err != nil {
			zerolog.Ctx(ctx).Warn().Err(err).Str("thread", msg.ThreadID).Msg("Failed to read starter of a started call")
		} else if chat != nil {
			live = chat.LiveMeeting
			meeting = chat.Meeting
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
		t.stopMeetingObserver(msg.ThreadID)
	} else if live != nil && meeting != nil {
		t.startMeetingObserver(ctx, msg.ThreadID, *meeting)
	}
	return name
}

// rosterDiff lists who joined and left between two roster snapshots, by MRI.
func rosterDiff(prev, curr map[string]msteams.Participant) (joined, left []msteams.Participant) {
	for mri, p := range curr {
		if _, ok := prev[mri]; !ok {
			joined = append(joined, p)
		}
	}
	for mri, p := range prev {
		if _, ok := curr[mri]; !ok {
			left = append(left, p)
		}
	}
	return joined, left
}

type meetingObserver struct {
	cancel context.CancelFunc
	call   *msteams.Call
}

// observeRetryAfter backs off retried observer starts for a thread whose
// last start failed, so a chat sync per pass does not hammer Teams.
const observeRetryAfter = 10 * time.Minute

func (t *TeamsClient) observesMeeting(threadID string) bool {
	t.observersLock.Lock()
	defer t.observersLock.Unlock()
	_, ok := t.observers[threadID]
	return ok
}

// bridgedShown reports whether a media-bridged call is already showing its
// roster in the room. An advertised Element Call with no bridged media
// (bridged == nil) shows no roster, so it does not block an observer.
func (t *TeamsClient) bridgedShown(roomID id.RoomID) bool {
	t.liveCallsLock.Lock()
	defer t.liveCallsLock.Unlock()
	live := t.liveCalls[roomID]
	return live != nil && live.bridged != nil
}

func (t *TeamsClient) otherLoginObservesRoom(ctx context.Context, threadID string, roomID id.RoomID) bool {
	for _, login := range t.UserLogin.User.GetUserLogins() {
		other, ok := login.Client.(*TeamsClient)
		if !ok || other == t || !other.observesMeeting(threadID) {
			continue
		}
		portal, err := t.Main.br.GetExistingPortalByKey(ctx, teamsid.MakePortalKey(threadID, other.UserLogin.ID, other.splitPortals()))
		if err == nil && portal != nil && portal.MXID == roomID {
			return true
		}
	}
	return false
}

func (t *TeamsClient) recordObserveFailure(threadID string) {
	t.observersLock.Lock()
	defer t.observersLock.Unlock()
	if t.observersFail == nil {
		t.observersFail = map[string]time.Time{}
	}
	t.observersFail[threadID] = time.Now()
}

// startMeetingObserver watches the roster of a live meeting the bridge is
// not bridged into, posting who is in it to the meeting chat's room. The
// observer subscribes to the meeting's roster only: it sends no media and no
// call invitation, and adds no participant to the meeting. It runs for the
// whole meeting and is started for every live meeting. One observer per
// thread; a bridged call already shows its roster, so it wins.
func (t *TeamsClient) startMeetingObserver(ctx context.Context, threadID string, meeting msteams.MeetingRef) {
	if !strings.HasSuffix(threadID, "@thread.v2") {
		return
	}
	t.observersLock.Lock()
	if t.observers == nil {
		t.observers = map[string]*meetingObserver{}
	}
	t.loopsLock.Lock()
	disconnected := t.disconnected
	t.loopsLock.Unlock()
	if disconnected {
		t.observersLock.Unlock()
		return
	}
	if _, ok := t.observers[threadID]; ok {
		t.observersLock.Unlock()
		return
	}
	if failedAt, ok := t.observersFail[threadID]; ok && time.Since(failedAt) < observeRetryAfter {
		t.observersLock.Unlock()
		return
	}
	t.observersLock.Unlock()
	t.observersLock.Lock()
	if t.observers == nil {
		t.observers = map[string]*meetingObserver{}
	}
	if _, ok := t.observers[threadID]; ok {
		t.observersLock.Unlock()
		return
	}
	obsCtx, cancel := context.WithCancel(t.UserLogin.Log.WithContext(context.Background()))
	obs := &meetingObserver{cancel: cancel}
	t.observers[threadID] = obs
	t.observersLock.Unlock()

	portal, err := t.Main.br.GetExistingPortalByKey(ctx, teamsid.MakePortalKey(threadID, t.UserLogin.ID, t.splitPortals()))
	if err != nil || portal == nil || portal.MXID == "" || t.bridgedShown(portal.MXID) {
		t.stopMeetingObserverIf(threadID, obs)
		return
	}
	t.loopsLock.Lock()
	disconnected = t.disconnected
	t.loopsLock.Unlock()
	if disconnected || t.otherLoginObservesRoom(ctx, threadID, portal.MXID) {
		t.stopMeetingObserverIf(threadID, obs)
		return
	}
	roomID := portal.MXID
	go func() {
		// WithoutCancel: a stop racing the join must not strand a
		// created conversation nobody can hang up; the cancelled check
		// below hangs up a call that landed after the stop instead.
		call, err := t.Client.ObserveMeeting(context.WithoutCancel(obsCtx), threadID, meeting, t.displayName())
		if err != nil {
			zerolog.Ctx(obsCtx).Warn().Err(err).Str("thread", threadID).Msg("Failed to observe a live meeting's roster")
			t.recordObserveFailure(threadID)
			t.stopMeetingObserverIf(threadID, obs)
			return
		}
		t.observersLock.Lock()
		obs.call = call
		delete(t.observersFail, threadID)
		t.observersLock.Unlock()
		if obsCtx.Err() != nil {
			// Stopped while the join was in flight: the slot is already
			// gone, so hang up directly instead of via stopIf.
			go func() {
				_ = call.Hangup(context.Background())
			}()
			t.stopMeetingObserverIf(threadID, obs)
			return
		}
		zerolog.Ctx(obsCtx).Info().Str("thread", threadID).Msg("Observing a live meeting's roster")
		t.observeRosterLoop(obsCtx, threadID, roomID, call, meeting.OrganizerID)
		t.stopMeetingObserverIf(threadID, obs)
	}()
}

// stopMeetingObserverIf stops the observer only if it is still the one
// registered for the thread, so a finishing goroutine cannot take down a
// newer observer a later start put in its place.
func (t *TeamsClient) stopMeetingObserverIf(threadID string, want *meetingObserver) {
	t.observersLock.Lock()
	obs, ok := t.observers[threadID]
	var call *msteams.Call
	if ok && obs == want {
		delete(t.observers, threadID)
		call = obs.call
	} else {
		ok = false
	}
	t.observersLock.Unlock()
	if !ok {
		return
	}
	obs.cancel()
	if call != nil {
		go func() {
			_ = call.Hangup(context.Background())
		}()
	}
}

func (t *TeamsClient) stopAllMeetingObservers() {
	type stopped struct {
		cancel context.CancelFunc
		call   *msteams.Call
	}
	t.observersLock.Lock()
	var list []stopped
	for _, obs := range t.observers {
		list = append(list, stopped{cancel: obs.cancel, call: obs.call})
	}
	t.observers = nil
	t.observersLock.Unlock()
	for _, s := range list {
		s.cancel()
		if s.call != nil {
			go func(call *msteams.Call) {
				_ = call.Hangup(context.Background())
			}(s.call)
		}
	}
}

func (t *TeamsClient) stopMeetingObserver(threadID string) {
	t.observersLock.Lock()
	obs, ok := t.observers[threadID]
	var call *msteams.Call
	if ok {
		delete(t.observers, threadID)
		call = obs.call
	}
	t.observersLock.Unlock()
	if !ok {
		return
	}
	obs.cancel()
	if call != nil {
		go func() {
			_ = call.Hangup(context.Background())
		}()
	}
}

func (t *TeamsClient) observerName(p msteams.Participant) string {
	if p.DisplayName != "" {
		return p.DisplayName
	}
	return t.starterDisplayName(p.MRI)
}

// observerLabel names a participant, marking the meeting's organizer so a
// notice never implies someone else is the organizer.
func (t *TeamsClient) observerLabel(p msteams.Participant, organizerID string) string {
	name := t.observerName(p)
	if organizerID != "" && p.MRI == organizerID {
		return name + " (organizer)"
	}
	return name
}

func (t *TeamsClient) postMeetingNotice(ctx context.Context, roomID id.RoomID, text string) {
	content := &event.Content{Parsed: &event.MessageEventContent{MsgType: event.MsgNotice, Body: text}}
	if _, err := t.Main.br.Bot.SendMessage(context.WithoutCancel(ctx), roomID, event.EventMessage, content, nil); err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).Stringer("room_id", roomID).Msg("Failed to post a meeting attendance notice")
	}
}

// observeRosterLoop watches the meeting's roster for its whole duration: it
// posts the people already present when it starts, then a notice for every
// person who joins or leaves, until the call ends.
func (t *TeamsClient) observeRosterLoop(ctx context.Context, threadID string, roomID id.RoomID, call *msteams.Call, organizerID string) {
	log := zerolog.Ctx(ctx).With().Str("thread", threadID).Logger()
	if t.bridgedShown(roomID) {
		// A bridged call in this room already shows the roster.
		return
	}
	eligible := func(p msteams.Participant) bool {
		// Every person counts, the organizer and your own account included;
		// only application/bot identities are left out.
		return p.MRI != "" && !strings.HasPrefix(p.MRI, "28:")
	}
	snapshot := func() map[string]msteams.Participant {
		out := map[string]msteams.Participant{}
		// Lobby waiters have no call endpoint yet, but they have joined
		// the meeting as far as anyone watching is concerned.
		for _, p := range append(call.Roster(), call.Lobby()...) {
			if eligible(p) {
				out[p.MRI] = p
			}
		}
		return out
	}
	prev := snapshot()
	reported := map[string]bool{}
	if len(prev) > 0 {
		type named struct{ name, mri string }
		pairs := make([]named, 0, len(prev))
		for _, p := range prev {
			pairs = append(pairs, named{t.observerLabel(p, organizerID), p.MRI})
		}
		slices.SortFunc(pairs, func(a, b named) int { return strings.Compare(a.name, b.name) })
		names := make([]string, 0, len(pairs))
		for _, pair := range pairs {
			names = append(names, pair.name)
		}
		t.postMeetingNotice(ctx, roomID, "In this meeting so far: "+strings.Join(names, ", "))
		for _, pair := range pairs {
			reported[pair.mri] = true
		}
	}
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-call.Ended():
			log.Info().Msg("Observed meeting call ended")
			return
		case <-call.RosterChanged():
		case <-ticker.C:
		}
		if t.bridgedShown(roomID) {
			return
		}
		curr := snapshot()
		joined, left := rosterDiff(prev, curr)
		slices.SortFunc(joined, func(a, b msteams.Participant) int { return strings.Compare(a.MRI, b.MRI) })
		for _, p := range joined {
			reported[p.MRI] = true
			t.postMeetingNotice(ctx, roomID, fmt.Sprintf("%s joined the meeting", t.observerLabel(p, organizerID)))
		}
		for _, p := range left {
			if reported[p.MRI] {
				t.postMeetingNotice(ctx, roomID, fmt.Sprintf("%s left the meeting", t.observerLabel(p, organizerID)))
			}
			log.Info().Str("participant", p.MRI).Msg("Participant left the observed meeting")
		}
		prev = curr
	}
}
