// Package tgstore backs the service with Telegram documents in one or two private channels.
package tgstore

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/telegram/query/dialogs"
	"github.com/gotd/td/tg"
	"golang.org/x/term"
)

type Store struct {
	uploadConnections int64
	client            *telegram.Client
	watch             telegram.Middleware
	channels          map[string]*tg.Channel
	threads           int
	limit             int
	restores          *downloader.Scheduler
}

type terminalAuth struct{ auth.UserAuthenticator }

func secret(prompt string) (string, error) {
	fmt.Print(prompt)
	input, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Println()
	return string(input), err
}

func (terminalAuth) Password(context.Context) (string, error) {
	return secret("Telegram 2FA password: ")
}

func authorize(ctx context.Context, c *telegram.Client, phone string) error {
	if phone == "" {
		fmt.Print("Phone with country code (+66...): ")
		if _, err := fmt.Scanln(&phone); err != nil {
			return err
		}
	}
	code := auth.CodeAuthenticatorFunc(func(_ context.Context, _ *tg.AuthSentCode) (string, error) {
		v, err := secret("Telegram login code: ")
		return strings.TrimSpace(v), err
	})
	a := terminalAuth{auth.Constant(phone, "", code)}
	return c.Auth().IfNecessary(ctx, auth.NewFlow(a, auth.SendCodeOptions{}))
}

func (s *Store) bind(ch *tg.Channel, source, processed int64) {
	if ch.ID == source {
		s.channels["source"] = ch
	}
	if ch.ID == processed {
		s.channels["processed"] = ch
	}
}

func (s *Store) SharedChannel() bool {
	source, processed := s.channels["source"], s.channels["processed"]
	return source != nil && processed != nil && source.ID == processed.ID
}

func persistent(d tg.DialogClass) bool {
	dialog, ok := d.(*tg.Dialog)
	return ok && dialog.TTLPeriod == 0
}

func eligible(c *tg.Channel) bool {
	return readable(c) && (c.Creator || c.AdminRights.PostMessages && c.AdminRights.DeleteMessages)
}

func readable(c *tg.Channel) bool {
	if !c.Broadcast || c.Username != "" || c.Left || c.BannedRights.ViewMessages {
		return false
	}
	for _, u := range c.Usernames {
		if u.Active {
			return false
		}
	}
	return true
}

func discover(ctx context.Context, client *telegram.Client) (map[int64]*tg.Channel, error) {
	found := make(map[int64]*tg.Channel)
	err := dialogs.NewQueryBuilder(client.API()).ForEachFolder(ctx, 100, func(_ context.Context, _ int, e dialogs.Elem) error {
		p, ok := e.Peer.(*tg.InputPeerChannel)
		if !ok || !persistent(e.Dialog) {
			return nil
		}
		if ch, ok := e.Entities.Channel(p.ChannelID); ok && readable(ch) {
			found[ch.ID] = ch
		}
		return nil
	})
	return found, err
}
