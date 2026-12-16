package tgstore

import (
	"context"
	"errors"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

type botChannelReader interface {
	channelReader
	ChannelsGetChannels(context.Context, []tg.InputChannelClass) (tg.MessagesChatsClass, error)
	ChannelsGetParticipant(context.Context, *tg.ChannelsGetParticipantRequest) (*tg.ChannelsChannelParticipant, error)
}

// Only report fixed descriptions and known Telegram error codes. Never include
// a raw upstream error or an access hash in the dashboard.
var botAccessReasons = map[string]string{
	"CHANNEL_INVALID":        "Telegram ไม่รู้จักแชนแนลนี้ ตรวจ Channel ID และชื่อ Bot ที่เพิ่ม",
	"CHANNEL_PRIVATE":        "ตรวจว่าเพิ่ม Bot ชื่อนี้ในแชนแนลที่เลือกแล้ว",
	"CHANNEL_FORBIDDEN":      "Telegram ไม่อนุญาตให้ Bot ดูแชนแนลนี้ ตรวจรายชื่อผู้ดูแล",
	"USER_BANNED_IN_CHANNEL": "Bot ถูกจำกัดการเข้าถึงแชนแนลนี้",
	"USER_NOT_PARTICIPANT":   "Bot ตัวนี้ไม่ได้เป็นสมาชิกของแชนแนลที่เลือก",
	"CHAT_ADMIN_REQUIRED":    "Telegram กำหนดให้ Bot เป็นผู้ดูแลเพื่อเช็กสิทธิ์",
	"BOT_METHOD_INVALID":     "Telegram ไม่อนุญาตให้ Bot ใช้คำสั่งนี้",
	"CHANNEL_PUBLIC":         "Storage ต้องเป็นแชนแนลส่วนตัวที่ไม่มีชื่อผู้ใช้สาธารณะ",
	"NOT_BROADCAST":          "Storage ต้องเป็นแชนแนลแบบประกาศ",
	"AUTO_DELETE":            "ปิดการลบข้อความอัตโนมัติของแชนแนลก่อนใช้งาน",
	"BOT_ID_MISMATCH":        "รหัสสมาชิกที่ตอบกลับไม่ตรงกับ Bot ที่เข้าสู่ระบบ",
	"CHANNEL_ID_MISMATCH":    "แชนแนลที่ตอบกลับไม่ตรงกับ Storage ที่เลือก",
	"CHANNEL_INCOMPLETE":     "Telegram ส่งข้อมูลแชนแนลไม่ครบ ลองตรวจสิทธิ์อีกครั้ง",
}

// The bot can only address a known channel. Never borrow another account's
// access hash. Only reuse a full peer from this bot's current session.
func botStorage(ctx context.Context, api botChannelReader, botID, id int64, known *tg.Channel) (map[int64]*tg.Channel, map[int64]string, error) {
	found := make(map[int64]*tg.Channel)
	issues := make(map[int64]string)
	if id <= 0 {
		return found, issues, nil
	}
	ch, stage, err := lookupBotChannel(ctx, api, botID, id, known)
	if err == nil && ch != nil {
		found[id] = ch
		return found, issues, nil
	}
	if err != nil {
		for code, reason := range botAccessReasons {
			if tgerr.Is(err, code) {
				issues[id] = reason + " (" + code + " · " + stage + ")"
				return found, issues, nil
			}
		}
		msg := "ติดต่อ Telegram ไม่สำเร็จ ลองตรวจอีกครั้ง"
		if errors.Is(err, context.DeadlineExceeded) {
			msg = "หมดเวลารอข้อมูลจาก Telegram"
		}
		if _, wait := tgerr.AsFloodWait(err); wait {
			msg = "Telegram จำกัดการเรียกชั่วคราว รอตามเวลาที่แสดง"
		}
		issues[id] = msg + " (" + stage + ")"
		return found, issues, err
	}
	issues[id] = botAccessReasons[stage] + " (" + stage + ")"
	return found, issues, nil
}

func botPeer(chats []tg.ChatClass, id int64) (*tg.Channel, bool) {
	for _, chat := range chats {
		switch c := chat.(type) {
		case *tg.Channel:
			if c != nil && c.ID == id {
				return c, false
			}
		case *tg.ChannelForbidden:
			if c != nil && c.ID == id {
				return nil, true
			}
		}
	}
	return nil, false
}

func lookupBotChannel(ctx context.Context, api botChannelReader, botID, id int64, known *tg.Channel) (*tg.Channel, string, error) {
	input := &tg.InputChannel{ChannelID: id}
	if known != nil && !known.Min && known.ID == id {
		input = known.AsInput()
	}
	full, err := api.ChannelsGetFullChannel(ctx, input)
	// If Telegram rejected the initial hash, resolve the peer using the bot
	// session and retry once with a different, full access hash.
	var resolved *tg.Channel
	resolve := func(peer *tg.InputChannel) (*tg.Channel, string, error) {
		list, e := api.ChannelsGetChannels(ctx, []tg.InputChannelClass{peer})
		if e != nil {
			return nil, "GET_CHANNELS", e
		}
		if list == nil {
			return nil, "CHANNEL_INCOMPLETE", nil
		}
		ch, forbidden := botPeer(list.GetChats(), id)
		if forbidden {
			return nil, "CHANNEL_FORBIDDEN", nil
		}
		if ch == nil || ch.Min {
			return nil, "CHANNEL_INCOMPLETE", nil
		}
		return ch, "", nil
	}
	if tgerr.Is(err, "CHANNEL_INVALID", "CHANNEL_PRIVATE") {
		peer, reason, e := resolve(&tg.InputChannel{ChannelID: id})
		if peer == nil {
			return nil, reason, e
		}
		if peer.AsInput().AccessHash != input.AccessHash {
			resolved = peer
			full, err = api.ChannelsGetFullChannel(ctx, peer.AsInput())
		}
	}
	if err != nil {
		return nil, "GET_FULL_CHANNEL", err
	}
	if full == nil {
		return nil, "CHANNEL_INCOMPLETE", nil
	}
	info, ok := full.FullChat.(*tg.ChannelFull)
	if !ok || info == nil {
		return nil, "CHANNEL_INCOMPLETE", nil
	}
	if info.ID != id {
		return nil, "CHANNEL_ID_MISMATCH", nil
	}
	if info.TTLPeriod != 0 {
		return nil, "AUTO_DELETE", nil
	}
	ch, forbidden := botPeer(full.Chats, id)
	if forbidden {
		return nil, "CHANNEL_FORBIDDEN", nil
	}
	partial := ch == nil || ch.Min
	if partial {
		ch = resolved
		if ch == nil {
			var reason string
			ch, reason, err = resolve(input)
			if ch == nil && reason != "CHANNEL_INCOMPLETE" {
				return nil, reason, err
			}
		}
	}
	if ch != nil {
		if reason := botChannelIssue(ch); reason != "" {
			return nil, reason, nil
		}
		if !partial && eligible(ch) {
			return ch, "", nil
		}
		input = ch.AsInput()
	}

	// Chat lists may omit admin data. Query the bot itself, never the channel
	// owner or another administrator, and replace rather than merge old rights.
	result, err := api.ChannelsGetParticipant(ctx, &tg.ChannelsGetParticipantRequest{
		Channel: input, Participant: &tg.InputPeerSelf{},
	})
	if err != nil {
		return nil, "GET_PARTICIPANT", err
	}
	if result == nil {
		return nil, "CHANNEL_INCOMPLETE", nil
	}
	if ch == nil {
		// A partial peer alone cannot prove that this is a private broadcast channel.
		ch, forbidden = botPeer(result.Chats, id)
		if forbidden {
			return nil, "CHANNEL_FORBIDDEN", nil
		}
		if ch == nil || ch.Min {
			return nil, "CHANNEL_INCOMPLETE", nil
		}
		if reason := botChannelIssue(ch); reason != "" {
			return nil, reason, nil
		}
	}
	verified := *ch
	verified.Creator = false
	verified.AdminRights = tg.ChatAdminRights{}
	verified.Flags.Unset(14) // channel.admin_rights is flags.14 in the Telegram schema.
	var userID int64
	switch p := result.Participant.(type) {
	case *tg.ChannelParticipantAdmin:
		userID = p.UserID
		verified.SetAdminRights(p.AdminRights)
	case *tg.ChannelParticipantSelf:
		userID = p.UserID
	case *tg.ChannelParticipant:
		userID = p.UserID
	case *tg.ChannelParticipantBanned:
		return nil, "USER_BANNED_IN_CHANNEL", nil
	case *tg.ChannelParticipantLeft:
		return nil, "USER_NOT_PARTICIPANT", nil
	default:
		return nil, "CHANNEL_INCOMPLETE", nil
	}
	if userID <= 0 || userID != botID {
		return nil, "BOT_ID_MISMATCH", nil
	}
	return &verified, "", nil
}

func botChannelIssue(ch *tg.Channel) string {
	if !ch.Broadcast {
		return "NOT_BROADCAST"
	}
	if ch.Left {
		return "USER_NOT_PARTICIPANT"
	}
	if ch.BannedRights.ViewMessages {
		return "USER_BANNED_IN_CHANNEL"
	}
	if !readable(ch) {
		return "CHANNEL_PUBLIC"
	}
	return ""
}
