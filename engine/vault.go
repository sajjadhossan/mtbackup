package main

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/gotd/td/crypto"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// inputPeerForDialog converts a dialog peer into its input peer using the
// access hashes from the chats/users list returned by messages.getDialogs.
func inputPeerForDialog(peer tg.PeerClass, chats []tg.ChatClass, users []tg.UserClass) tg.InputPeerClass {
	switch p := peer.(type) {
	case *tg.PeerChannel:
		for _, c := range chats {
			if ch, ok := c.(*tg.Channel); ok && ch != nil && ch.ID == p.ChannelID {
				return &tg.InputPeerChannel{ChannelID: ch.ID, AccessHash: ch.AccessHash}
			}
		}
	case *tg.PeerUser:
		for _, u := range users {
			if usr, ok := u.(*tg.User); ok && usr != nil && usr.ID == p.UserID {
				return &tg.InputPeerUser{UserID: usr.ID, AccessHash: usr.AccessHash}
			}
		}
	case *tg.PeerChat:
		return &tg.InputPeerChat{ChatID: p.ChatID}
	}
	return nil
}

// findExistingVault looks through the account's dialogs (normal and archived)
// for a private broadcast channel previously created by MTBackup with the
// configured title. Adopting it lets several phones signed into the same
// Telegram account share one vault and one combined gallery.
func findExistingVault(ctx context.Context, api *tg.Client, title string) *tg.Channel {
	want := strings.TrimSpace(title)
	if want == "" {
		return nil
	}
	for _, folderID := range []int{0, 1} {
		offsetDate, offsetID := 0, 0
		var offsetPeer tg.InputPeerClass = &tg.InputPeerEmpty{}
		for page := 0; page < 5; page++ {
			res, err := api.MessagesGetDialogs(ctx, &tg.MessagesGetDialogsRequest{
				FolderID:   folderID,
				OffsetDate: offsetDate,
				OffsetID:   offsetID,
				OffsetPeer: offsetPeer,
				Limit:      100,
			})
			if err != nil {
				break
			}
			var dialogs []tg.DialogClass
			var chats []tg.ChatClass
			var users []tg.UserClass
			var msgs []tg.MessageClass
			switch v := res.(type) {
			case *tg.MessagesDialogs:
				dialogs, chats, users, msgs = v.Dialogs, v.Chats, v.Users, v.Messages
			case *tg.MessagesDialogsSlice:
				dialogs, chats, users, msgs = v.Dialogs, v.Chats, v.Users, v.Messages
			default:
				dialogs = nil
			}
			for _, c := range chats {
				ch, ok := c.(*tg.Channel)
				if !ok || ch == nil || ch.Left || ch.Megagroup || !ch.Broadcast || !ch.Creator {
					continue
				}
				if strings.TrimSpace(ch.Title) == want {
					return ch
				}
			}
			if len(dialogs) < 100 {
				break
			}
			last, ok := dialogs[len(dialogs)-1].(*tg.Dialog)
			if !ok || last == nil {
				break
			}
			offsetID = last.TopMessage
			offsetDate = 0
			for _, mc := range msgs {
				if msg, ok := mc.(*tg.Message); ok && msg != nil && msg.ID == last.TopMessage {
					offsetDate = msg.Date
					break
				}
			}
			offsetPeer = inputPeerForDialog(last.Peer, chats, users)
			if offsetPeer == nil {
				break
			}
		}
	}
	return nil
}

func randomInt64() int64 {
	v, err := crypto.RandInt64(crypto.DefaultRand())
	if err != nil {
		return time.Now().UnixNano()
	}
	return v
}

// ensureVault makes sure a destination for backups exists. By default it
// creates a private Telegram channel ("MTBackup Vault") that acts as the backup
// folder; when the user selects Saved Messages mode (or channel creation is not
// possible) backups go to the user's own Saved Messages.
func (m *Manager) ensureVault(ctx context.Context, client *telegram.Client) error {
	m.mu.RLock()
	mode := m.cfg.VaultMode
	channelID := m.cfg.VaultChannelID
	useSaved := m.cfg.UseSaved
	title := m.cfg.VaultTitle
	m.mu.RUnlock()

	if mode == VaultModeSaved {
		m.mu.Lock()
		m.cfg.UseSaved = true
		m.vaultNote = ""
		m.mu.Unlock()
		return nil
	}
	if channelID != 0 && !useSaved {
		return nil
	}

	api := client.API()
	// Reuse a vault channel created earlier (for example by another phone
	// signed into the same account) instead of creating a duplicate one.
	if existing := findExistingVault(ctx, api, title); existing != nil {
		m.mu.Lock()
		m.cfg.VaultChannelID = existing.ID
		m.cfg.VaultAccessHash = existing.AccessHash
		m.cfg.UseSaved = false
		m.vaultNote = ""
		m.mu.Unlock()
		m.logf("বিদ্যমান ভল্ট চ্যানেল পাওয়া গেছে: %s", title)
		return nil
	}
	var (
		upd tg.UpdatesClass
		err error
	)
	for attempt := 0; attempt < 2; attempt++ {
		upd, err = api.ChannelsCreateChannel(ctx, &tg.ChannelsCreateChannelRequest{
			Title:     title,
			About:     "MTBackup — automatic Telegram cloud backup vault.",
			Broadcast: true,
			Megagroup: false,
		})
		if d, ok := tgerr.AsFloodWait(err); ok && d < 60*time.Second {
			select {
			case <-time.After(d + time.Second):
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		break
	}
	if err == nil {
		var ch *tg.Channel
		if u, ok := upd.(*tg.Updates); ok {
			for _, c := range u.Chats {
				if cc, ok := c.(*tg.Channel); ok {
					ch = cc
					break
				}
			}
		}
		if ch != nil {
			m.mu.Lock()
			m.cfg.VaultChannelID = ch.ID
			m.cfg.VaultAccessHash = ch.AccessHash
			m.cfg.UseSaved = false
			m.vaultNote = ""
			m.mu.Unlock()
			m.logf("প্রাইভেট ভল্ট চ্যানেল তৈরি হয়েছে: %s", title)
			return nil
		}
		err = errors.New("ভল্ট চ্যানেলের তথ্য পাওয়া যায়নি")
	}

	if tgerr.Is(err, "CHANNELS_TOO_MUCH", "CHAT_WRITE_FORBIDDEN", "USER_RESTRICTED", "CHAT_ADMIN_REQUIRED") {
		m.mu.Lock()
		m.cfg.UseSaved = true
		m.vaultNote = "চ্যানেল তৈরি করা যায়নি — Saved Messages ব্যবহার হচ্ছে"
		m.mu.Unlock()
	}
	return err
}

// vaultPeerLocked returns the destination peer; caller must hold m.mu.
func (m *Manager) vaultPeerLocked() tg.InputPeerClass {
	if m.cfg.VaultMode == VaultModeSaved || m.cfg.UseSaved || m.cfg.VaultChannelID == 0 {
		return &tg.InputPeerSelf{}
	}
	return &tg.InputPeerChannel{ChannelID: m.cfg.VaultChannelID, AccessHash: m.cfg.VaultAccessHash}
}

// vaultPeer returns the destination peer for backups.
func (m *Manager) vaultPeer() tg.InputPeerClass {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.vaultPeerLocked()
}

// deleteVaultMessage removes a message (e.g. an older manifest) from the vault.
func (m *Manager) deleteVaultMessage(ctx context.Context, api *tg.Client, msgID int) error {
	if msgID <= 0 {
		return nil
	}
	m.mu.RLock()
	useSaved := m.cfg.VaultMode == VaultModeSaved || m.cfg.UseSaved || m.cfg.VaultChannelID == 0
	chID := m.cfg.VaultChannelID
	access := m.cfg.VaultAccessHash
	m.mu.RUnlock()
	if useSaved {
		_, err := api.MessagesDeleteMessages(ctx, &tg.MessagesDeleteMessagesRequest{
			Revoke: true,
			ID:     []int{msgID},
		})
		return err
	}
	_, err := api.ChannelsDeleteMessages(ctx, &tg.ChannelsDeleteMessagesRequest{
		Channel: &tg.InputChannel{ChannelID: chID, AccessHash: access},
		ID:      []int{msgID},
	})
	return err
}

// resetVaultChannel forgets the stored channel so it can be recreated.
func (m *Manager) resetVaultChannel() {
	m.mu.Lock()
	m.cfg.VaultChannelID = 0
	m.cfg.VaultAccessHash = 0
	m.cfg.UseSaved = false
	m.vaultNote = ""
	m.lastVaultAttempt = time.Time{}
	m.st.ManifestMsgID = 0
	// Remote records belonged to the old vault and can no longer be fetched.
	for k, rec := range m.st.Files {
		if rec != nil && rec.Remote {
			delete(m.st.Files, k)
		}
	}
	m.st.VaultKey = ""
	m.st.VaultTopID = 0
	m.st.VaultSyncedAt = time.Time{}
	m.mu.Unlock()
	m.persistConfig()
}
