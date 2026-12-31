package main

import (
	"context"
	"errors"
	"time"

	"github.com/gotd/td/crypto"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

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
	m.mu.Unlock()
	m.persistConfig()
}
