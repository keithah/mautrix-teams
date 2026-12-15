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

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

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
// normally tracks live meetings is turned off, and starts a roster observer
// for each live meeting it has not seen yet.
func (t *TeamsClient) cacheLiveMeetings(ctx context.Context, chats []msteams.Chat) {
	for i := range chats {
		live := chats[i].LiveMeeting
		meeting := chats[i].Meeting
		topic := chats[i].Topic
		// The conversations list may omit liveState or the meeting
		// property; for an allowlisted topic, read the full thread so a
		// meeting that is already live still gets its observer.
		fetchFailed := false
		if t.Main.Config.Calls.ShouldObserveMeeting(chats[i].Topic) && (live == nil || meeting == nil) {
			fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			chat, err := t.Client.GetChat(fetchCtx, chats[i].ID)
			cancel()
			if err != nil {
				fetchFailed = true
				zerolog.Ctx(ctx).Warn().Err(err).Str("thread", chats[i].ID).Msg("Failed to read an allowlisted meeting's live state")
			} else if chat != nil {
				live = chat.LiveMeeting
				meeting = chat.Meeting
				if chat.Topic != "" {
					topic = chat.Topic
				}
			}
		}
		if live == nil {
			if meeting != nil && !fetchFailed {
				// A meeting chat a sync no longer reports live has ended
				// (or never started): its observer and cached starter
				// have nothing left to describe.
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
		// A roster observer joins the meeting as the user, so it runs
		// only for topics on the observe_meeting_topics allowlist.
		if meeting != nil && t.Main.Config.Calls.ShouldObserveMeeting(topic) {
			t.startMeetingObserver(ctx, chats[i].ID, *meeting)
		}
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
	var topic string
	if !ended && strings.HasSuffix(msg.ThreadID, "@thread.v2") {
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		chat, err := t.Client.GetChat(fetchCtx, msg.ThreadID)
		cancel()
		if err != nil {
			zerolog.Ctx(ctx).Warn().Err(err).Str("thread", msg.ThreadID).Msg("Failed to read starter of a started call")
		} else if chat != nil {
			live = chat.LiveMeeting
			meeting = chat.Meeting
			topic = chat.Topic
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
	} else if live != nil && meeting != nil && t.Main.Config.Calls.ShouldObserveMeeting(topic) {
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

// maxReportedJoiners caps join reporting at the first few arrivals; in a
// large meeting nobody needs a notice per participant.
const maxReportedJoiners = 3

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
// observer joins the meeting's conversation with no media, so the user
// appears in its participant list for as long as it runs; callers start it
// only for topics on the observe_meeting_topics allowlist. One observer
// per thread; a bridged call already shows its roster, so it wins.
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
		t.observeRosterLoop(obsCtx, threadID, roomID, call)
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

func (t *TeamsClient) postMeetingNotice(ctx context.Context, roomID id.RoomID, text string) {
	content := &event.Content{Parsed: &event.MessageEventContent{MsgType: event.MsgNotice, Body: text}}
	if _, err := t.Main.br.Bot.SendMessage(context.WithoutCancel(ctx), roomID, event.EventMessage, content, nil); err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).Stringer("room_id", roomID).Msg("Failed to post a meeting attendance notice")
	}
}

// observeRosterLoop reports the first few people in the meeting and posts
// the roster it first sees as one list, then watches for changes.
func (t *TeamsClient) observeRosterLoop(ctx context.Context, threadID string, roomID id.RoomID, call *msteams.Call) {
	log := zerolog.Ctx(ctx).With().Str("thread", threadID).Logger()
	if t.bridgedShown(roomID) {
		// A bridged call in this room already shows the roster.
		return
	}
	eligible := func(p msteams.Participant) bool {
		return p.MRI != t.UserMRI && !strings.HasPrefix(p.MRI, "28:")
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
			pairs = append(pairs, named{t.observerName(p), p.MRI})
		}
		slices.SortFunc(pairs, func(a, b named) int { return strings.Compare(a.name, b.name) })
		names := make([]string, 0, len(pairs))
		for _, pair := range pairs {
			names = append(names, pair.name)
		}
		text := "In this meeting so far: " + strings.Join(names[:min(len(names), maxReportedJoiners)], ", ")
		if len(names) > maxReportedJoiners {
			text += fmt.Sprintf(" (+%d more)", len(names)-maxReportedJoiners)
		}
		t.postMeetingNotice(ctx, roomID, text)
		// Only the people the baseline actually named count as reported,
		// so a later leave notice never announces someone nobody saw join.
		for _, pair := range pairs[:min(len(pairs), maxReportedJoiners)] {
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
			if len(reported) < maxReportedJoiners {
				reported[p.MRI] = true
				t.postMeetingNotice(ctx, roomID, fmt.Sprintf("%s joined the meeting", t.observerName(p)))
			}
		}
		for _, p := range left {
			if reported[p.MRI] {
				t.postMeetingNotice(ctx, roomID, fmt.Sprintf("%s left the meeting", t.observerName(p)))
			}
			log.Info().Str("participant", p.MRI).Msg("Participant left the observed meeting")
		}
		prev = curr
	}
}
