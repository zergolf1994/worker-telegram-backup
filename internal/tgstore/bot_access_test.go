package tgstore

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

const testStorageID int64 = 5400000123
const testBotID int64 = 8800000471

type botAccessRPC struct {
	full                  *tg.MessagesChatFull
	peer                  tg.ChatClass
	self                  tg.ChannelParticipantClass
	memberChats           []tg.ChatClass
	denyZero              bool
	resolveErr, memberErr error
	hashes                []int64
	memberChecks, lookups int
}

func (a *botAccessRPC) ChannelsGetFullChannel(_ context.Context, input tg.InputChannelClass) (*tg.MessagesChatFull, error) {
	c := input.(*tg.InputChannel)
	a.hashes = append(a.hashes, c.AccessHash)
	if c.ChannelID != testStorageID || a.denyZero && c.AccessHash == 0 {
		return nil, tgerr.New(400, "CHANNEL_INVALID")
	}
	return a.full, nil
}
func (a *botAccessRPC) ChannelsGetChannels(_ context.Context, inputs []tg.InputChannelClass) (tg.MessagesChatsClass, error) {
	a.lookups++
	if len(inputs) != 1 || inputs[0].(*tg.InputChannel).ChannelID != testStorageID {
		return nil, errors.New("wrong channel")
	}
	return &tg.MessagesChats{Chats: []tg.ChatClass{a.peer}}, a.resolveErr
}
func (a *botAccessRPC) ChannelsGetParticipant(_ context.Context, r *tg.ChannelsGetParticipantRequest) (*tg.ChannelsChannelParticipant, error) {
	a.memberChecks++
	if _, ok := r.Participant.(*tg.InputPeerSelf); !ok || r.Channel.(*tg.InputChannel).ChannelID != testStorageID {
		return nil, errors.New("not self")
	}
	return &tg.ChannelsChannelParticipant{Participant: a.self, Chats: a.memberChats}, a.memberErr
}
func botAccessFixture() *botAccessRPC {
	peer := &tg.Channel{ID: testStorageID, Broadcast: true, Title: "private"}
	peer.SetAccessHash(304)
	return &botAccessRPC{
		full: &tg.MessagesChatFull{FullChat: &tg.ChannelFull{ID: testStorageID}, Chats: []tg.ChatClass{&tg.Channel{ID: testStorageID, Min: true, Broadcast: true}}},
		peer: peer, self: &tg.ChannelParticipantAdmin{UserID: testBotID, Self: true, AdminRights: tg.ChatAdminRights{PostMessages: true, DeleteMessages: true}},
	}
}

func TestBotAccessPartialAndMissingChannel(t *testing.T) {
	for _, missing := range []bool{true, false} {
		a := botAccessFixture()
		if missing {
			a.full.Chats = nil
		}
		found, _, err := botStorage(t.Context(), a, testBotID, testStorageID, nil)
		ch := found[testStorageID]
		if err != nil || ch == nil || !eligible(ch) || ch.AsInput().AccessHash != 304 || a.memberChecks != 1 {
			t.Fatalf("missing=%v peer=%v failure=%v", missing, ch != nil, err)
		}
		if _, yes := ch.GetAdminRights(); !yes {
			t.Fatal("admin flag not set")
		}
	}
}
func TestBotAccessParticipantIncludesChannel(t *testing.T) {
	a := botAccessFixture()
	a.memberChats = []tg.ChatClass{a.peer}
	a.peer = &tg.Channel{ID: testStorageID, Min: true}
	found, issues, err := botStorage(t.Context(), a, testBotID, testStorageID, nil)
	if err != nil || found[testStorageID] == nil || !eligible(found[testStorageID]) {
		t.Fatal("lost full channel returned with membership", issues, err)
	}
}
func TestBotAccessCurrentMemberDoesNotInheritOtherAdmin(t *testing.T) {
	a := botAccessFixture()
	a.peer.(*tg.Channel).SetAdminRights(tg.ChatAdminRights{PostMessages: true, DeleteMessages: true})
	a.self = &tg.ChannelParticipantSelf{UserID: testBotID}
	found, issues, err := botStorage(t.Context(), a, testBotID, testStorageID, nil)
	ch := found[testStorageID]
	if err != nil || ch == nil || eligible(ch) || capabilities(ch).Delete {
		t.Fatal("wrong role", issues, err)
	}
	if _, admin := ch.GetAdminRights(); admin {
		t.Fatal("stale administrator")
	}
}
func TestBotAccessResolvesHashAndRechecksRights(t *testing.T) {
	a := botAccessFixture()
	a.denyZero = true
	found, _, err := botStorage(t.Context(), a, testBotID, testStorageID, nil)
	if err != nil || found[testStorageID] == nil || len(a.hashes) != 2 || a.hashes[1] != 304 {
		t.Fatal(err, a.hashes)
	}
	a.self.(*tg.ChannelParticipantAdmin).AdminRights.DeleteMessages = false
	updated, issues, err := botStorage(t.Context(), a, testBotID, testStorageID, found[testStorageID])
	if err != nil || len(issues) != 0 || updated[testStorageID] == nil || eligible(updated[testStorageID]) || !readable(updated[testStorageID]) || !eligible(found[testStorageID]) {
		t.Fatal("wrong permissions or mutated old entry", err)
	}
}
func TestBotAccessDeniedReasons(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*botAccessRPC)
		reason string
	}{
		{"ttl", func(a *botAccessRPC) { a.full.FullChat.(*tg.ChannelFull).TTLPeriod = 60 }, "AUTO_DELETE"},
		{"wrong id", func(a *botAccessRPC) { a.full.FullChat.(*tg.ChannelFull).ID++ }, "CHANNEL_ID_MISMATCH"},
		{"public", func(a *botAccessRPC) { a.peer.(*tg.Channel).Username = "public" }, "CHANNEL_PUBLIC"},
		{"not member", func(a *botAccessRPC) { a.memberErr = tgerr.New(400, "USER_NOT_PARTICIPANT") }, "USER_NOT_PARTICIPANT"},
		{"other admin", func(a *botAccessRPC) { a.self.(*tg.ChannelParticipantAdmin).UserID++ }, "BOT_ID_MISMATCH"},
		{"private", func(a *botAccessRPC) { a.resolveErr = tgerr.New(406, "CHANNEL_PRIVATE") }, "CHANNEL_PRIVATE"},
		{"incomplete", func(a *botAccessRPC) { a.peer.(*tg.Channel).Min = true }, "CHANNEL_INCOMPLETE"},
		{"forbidden", func(a *botAccessRPC) { a.peer = &tg.ChannelForbidden{ID: testStorageID} }, "CHANNEL_FORBIDDEN"},
		{"transient", func(a *botAccessRPC) { a.memberErr = errors.New("secret-test-value") }, "GET_PARTICIPANT"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := botAccessFixture()
			tt.change(a)
			found, issues, _ := botStorage(t.Context(), a, testBotID, testStorageID, nil)
			msg := issues[testStorageID]
			if found[testStorageID] != nil || !strings.Contains(msg, tt.reason) || strings.Contains(msg, "secret-test-value") {
				t.Fatalf("unexpected access or diagnostic %q", msg)
			}
		})
	}
}
