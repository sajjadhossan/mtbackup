package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// AuthResult is returned by the login endpoints.
type AuthResult struct {
	OK         bool      `json:"ok"`
	Step       string    `json:"step"` // code, password, done
	Info       string    `json:"info,omitempty"`
	CodeLength int       `json:"code_length,omitempty"`
	Timeout    int       `json:"timeout,omitempty"`
	User       *UserInfo `json:"user,omitempty"`
}

var errPasswordInvalidMsg = errors.New("দুই-ধাপ যাচাই (2FA) পাসওয়ার্ড সঠিক নয়")

// mapTGError converts Telegram RPC errors into user friendly Bengali messages.
func mapTGError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, auth.ErrPasswordInvalid) {
		return errPasswordInvalidMsg
	}
	if rpc, ok := tgerr.As(err); ok {
		switch rpc.Type {
		case tgerr.ErrFloodWait, tgerr.ErrPremiumFloodWait:
			return fmt.Errorf("অনেকবার চেষ্টা হয়েছে। %d সেকেন্ড পর আবার চেষ্টা করুন।", rpc.Argument)
		case "PHONE_NUMBER_INVALID":
			return errors.New("ফোন নাম্বার সঠিক নয়। দেশের কোডসহ দিন, যেমন +8801712345678")
		case "PHONE_NUMBER_BANNED":
			return errors.New("এই ফোন নাম্বারটি Telegram থেকে নিষিদ্ধ করা হয়েছে")
		case "PHONE_NUMBER_FLOOD":
			return errors.New("এই নাম্বারে অনেকবার কোড চাওয়া হয়েছে — কিছুক্ষণ পর চেষ্টা করুন")
		case "PHONE_CODE_INVALID":
			return errors.New("কোডটি সঠিক নয়। Telegram-এ আসা কোডটি আবার দেখে দিন")
		case "PHONE_CODE_EXPIRED":
			return errors.New("কোডের মেয়াদ শেষ হয়ে গেছে — “কোড আবার পাঠান” চাপুন")
		case "PHONE_CODE_EMPTY":
			return errors.New("কোড খালি রাখা যাবে না")
		case "SESSION_PASSWORD_NEEDED":
			return errors.New("দুই-ধাপ যাচাই (2FA) পাসওয়ার্ড প্রয়োজন")
		case "API_ID_INVALID", "API_ID_PUBLISHED_FLOOD":
			return errors.New("API ID/Hash সমস্যা। সেটিংসে my.telegram.org থেকে নেওয়া নিজের API ID ও API Hash দিন")
		case "API_ID_PUBLISHED_FLOOD_WAIT":
			return errors.New("API ID টি বেশি ব্যবহৃত হচ্ছে — নিজের API ID ও API Hash ব্যবহার করুন")
		case "AUTH_KEY_UNREGISTERED", "AUTH_KEY_INVALID", "SESSION_REVOKED", "USER_DEACTIVATED":
			return errors.New("সেশনটির মেয়াদ শেষ — আবার লগইন করুন")
		case "CHANNEL_INVALID", "CHANNEL_PRIVATE":
			return errors.New("ভল্ট চ্যানেলটি পাওয়া যাচ্ছে না — আবার তৈরি করা হবে")
		case "CHANNELS_TOO_MUCH":
			return errors.New("অনেক বেশি চ্যানেল তৈরি হয়ে গেছে — Saved Messages মোড ব্যবহার করুন")
		case "CHAT_WRITE_FORBIDDEN":
			return errors.New("ভল্টে লেখার অনুমতি নেই")
		case "USERNAME_NOT_OCCUPIED":
			return errors.New("ইউজারনেম পাওয়া যায়নি")
		case "TAKEOUT_INVALID":
			return errors.New("Telegram অনুরোধটি গ্রহণ করেনি")
		}
		if rpc.Code == 420 && strings.HasPrefix(rpc.Type, "FLOOD") {
			return fmt.Errorf("Telegram সাময়িকভাবে সীমিত করেছে — %d সেকেন্ড পর চেষ্টা করুন", rpc.Argument)
		}
		return fmt.Errorf("Telegram error: %s", rpc.Message)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("সময় শেষ হয়ে গেছে — ইন্টারনেট সংযোগ পরীক্ষা করে আবার চেষ্টা করুন")
	}
	if errors.Is(err, context.Canceled) {
		return errors.New("অনুরোধ বাতিল হয়েছে")
	}
	msg := err.Error()
	if len(msg) > 220 {
		msg = msg[:220]
	}
	return fmt.Errorf("সংযোগ সমস্যা: %s", msg)
}

// codeDeliveryInfo describes where Telegram sent the login code.
func codeDeliveryInfo(t tg.AuthSentCodeTypeClass) (hint string, length int) {
	switch v := t.(type) {
	case *tg.AuthSentCodeTypeApp:
		return fmt.Sprintf("Telegram অ্যাপে %d সংখ্যার কোড পাঠানো হয়েছে", v.Length), v.Length
	case *tg.AuthSentCodeTypeSMS:
		return fmt.Sprintf("SMS-এ %d সংখ্যার কোড পাঠানো হয়েছে", v.Length), v.Length
	case *tg.AuthSentCodeTypeCall:
		return fmt.Sprintf("ফোন কলে %d সংখ্যার কোড জানানো হবে", v.Length), v.Length
	case *tg.AuthSentCodeTypeFlashCall:
		return "ফ্ল্যাশ কল থেকে কোডটি দেখুন", 0
	case *tg.AuthSentCodeTypeMissedCall:
		return "মিসড কল থেকে কোডটি দেখুন", v.Length
	case *tg.AuthSentCodeTypeEmailCode:
		return "আপনার ইমেইলে কোড পাঠানো হয়েছে", 0
	case *tg.AuthSentCodeTypeFragmentSMS:
		return "Fragment SMS-এ কোড পাঠানো হয়েছে", 0
	default:
		return "Telegram কোড পাঠিয়েছে — মেসেজে দেখুন", 0
	}
}

// sanitizeCode removes separators and converts Bengali digits to ASCII.
func sanitizeCode(raw string) string {
	bn := []rune("০১২৩৪৫৬৭৮৯")
	var b strings.Builder
	for _, r := range raw {
		if i := strings.IndexRune(string(bn), r); i >= 0 {
			b.WriteByte(byte('0' + i))
			continue
		}
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// AuthStart sends a Telegram login code to the given phone number.
func (m *Manager) AuthStart(parent context.Context, rawPhone string) (*AuthResult, error) {
	phone, err := normalizePhone(rawPhone)
	if err != nil {
		return nil, err
	}
	ctx, client, cancel, err := m.apiContext(parent, 90*time.Second)
	if err != nil {
		return nil, err
	}
	defer cancel()

	if st, err := client.Auth().Status(ctx); err == nil && st.Authorized && st.User != nil {
		m.onAuthorized(ctx, client, st.User)
		return &AuthResult{OK: true, Step: "done", User: userInfoFromTG(st.User)}, nil
	}

	var res tg.AuthSentCodeClass
	for attempt := 0; attempt < 3; attempt++ {
		res, err = client.Auth().SendCode(ctx, phone, auth.SendCodeOptions{})
		if d, ok := tgerr.AsFloodWait(err); ok && d < 90*time.Second {
			m.logf("Telegram rate limit — %s অপেক্ষা করা হচ্ছে", d.Round(time.Second))
			select {
			case <-time.After(d + time.Second):
				continue
			case <-ctx.Done():
				return nil, mapTGError(ctx.Err())
			}
		}
		break
	}
	if err != nil {
		return nil, mapTGError(err)
	}

	switch v := res.(type) {
	case *tg.AuthSentCode:
		hint, length := codeDeliveryInfo(v.Type)
		m.mu.Lock()
		m.authPhone = phone
		m.phoneCodeHash = v.PhoneCodeHash
		m.authStep = "code"
		m.codeHint = hint
		m.needPassword = false
		m.lastError = ""
		m.cfg.Phone = phone
		m.phase = "unauthorized"
		m.mu.Unlock()
		m.persistConfig()
		m.logf("লগইন কোড চাওয়া হয়েছে: %s (%s)", maskPhone(phone), hint)
		return &AuthResult{OK: true, Step: "code", Info: hint, CodeLength: length, Timeout: v.Timeout}, nil
	case *tg.AuthSentCodeSuccess:
		var user *tg.User
		if a, ok := v.Authorization.(*tg.AuthAuthorization); ok {
			if u, ok := a.User.(*tg.User); ok {
				user = u
			}
		}
		if user == nil {
			user, _ = client.Self(ctx)
		}
		if user != nil {
			m.onAuthorized(ctx, client, user)
		}
		return &AuthResult{OK: true, Step: "done", User: userInfoFromTG(user)}, nil
	default:
		return nil, fmt.Errorf("অপ্রত্যাশিত Telegram রেসপন্স: %T", res)
	}
}

// AuthResend asks Telegram to resend the login code.
func (m *Manager) AuthResend(parent context.Context) (*AuthResult, error) {
	m.mu.RLock()
	phone, hash := m.authPhone, m.phoneCodeHash
	m.mu.RUnlock()
	if phone == "" || hash == "" {
		return nil, errors.New("আগে ফোন নাম্বার দিয়ে কোড পাঠান")
	}
	ctx, client, cancel, err := m.apiContext(parent, 60*time.Second)
	if err != nil {
		return nil, err
	}
	defer cancel()
	res, err := client.Auth().ResendCode(ctx, phone, hash)
	if err != nil {
		return nil, mapTGError(err)
	}
	switch v := res.(type) {
	case *tg.AuthSentCode:
		hint, length := codeDeliveryInfo(v.Type)
		m.mu.Lock()
		m.phoneCodeHash = v.PhoneCodeHash
		m.codeHint = hint
		m.authStep = "code"
		m.mu.Unlock()
		m.logf("লগইন কোড পুনরায় পাঠানো হয়েছে (%s)", hint)
		return &AuthResult{OK: true, Step: "code", Info: hint, CodeLength: length, Timeout: v.Timeout}, nil
	case *tg.AuthSentCodeSuccess:
		return &AuthResult{OK: true, Step: "code", Info: "কোড পাঠানো হয়েছে"}, nil
	default:
		return nil, fmt.Errorf("অপ্রত্যাশিত Telegram রেসপন্স: %T", res)
	}
}

// AuthSubmitCode verifies the login code. If the account has 2FA enabled the
// result asks for the password instead of completing login.
func (m *Manager) AuthSubmitCode(parent context.Context, rawCode string) (*AuthResult, error) {
	code := sanitizeCode(rawCode)
	if len(code) < 3 {
		return nil, errors.New("Telegram-এ আসা কোডটি লিখুন")
	}
	m.mu.RLock()
	phone, hash := m.authPhone, m.phoneCodeHash
	m.mu.RUnlock()
	if phone == "" || hash == "" {
		return nil, errors.New("আগে ফোন নাম্বার দিয়ে কোড পাঠান")
	}
	ctx, client, cancel, err := m.apiContext(parent, 120*time.Second)
	if err != nil {
		return nil, err
	}
	defer cancel()

	var res *tg.AuthAuthorization
	for attempt := 0; attempt < 3; attempt++ {
		res, err = client.Auth().SignIn(ctx, phone, code, hash)
		if errors.Is(err, auth.ErrPasswordAuthNeeded) {
			m.mu.Lock()
			m.authStep = "password"
			m.needPassword = true
			m.lastError = ""
			m.mu.Unlock()
			m.logf("২FA চালু আছে — পাসওয়ার্ড চাওয়া হচ্ছে")
			return &AuthResult{OK: true, Step: "password", Info: "আপনার অ্যাকাউন্টে দুই-ধাপ যাচাই (2FA) চালু আছে। পাসওয়ার্ড দিন।"}, nil
		}
		if d, ok := tgerr.AsFloodWait(err); ok && d < 90*time.Second {
			select {
			case <-time.After(d + time.Second):
				continue
			case <-ctx.Done():
				return nil, mapTGError(ctx.Err())
			}
		}
		break
	}
	if err != nil {
		return nil, mapTGError(err)
	}
	var user *tg.User
	if res != nil {
		if u, ok := res.User.(*tg.User); ok {
			user = u
		}
	}
	if user == nil {
		user, _ = client.Self(ctx)
	}
	if user == nil {
		return nil, errors.New("লগইন হয়েছে কিন্তু প্রোফাইল লোড করা যায়নি")
	}
	m.onAuthorized(ctx, client, user)
	return &AuthResult{OK: true, Step: "done", User: userInfoFromTG(user)}, nil
}

// AuthSubmitPassword completes a 2FA protected login.
func (m *Manager) AuthSubmitPassword(parent context.Context, password string) (*AuthResult, error) {
	if password == "" {
		return nil, errors.New("দুই-ধাপ যাচাই পাসওয়ার্ড লিখুন")
	}
	ctx, client, cancel, err := m.apiContext(parent, 120*time.Second)
	if err != nil {
		return nil, err
	}
	defer cancel()

	var res *tg.AuthAuthorization
	for attempt := 0; attempt < 2; attempt++ {
		res, err = client.Auth().Password(ctx, password)
		if d, ok := tgerr.AsFloodWait(err); ok && d < 60*time.Second {
			select {
			case <-time.After(d + time.Second):
				continue
			case <-ctx.Done():
				return nil, mapTGError(ctx.Err())
			}
		}
		break
	}
	if err != nil {
		return nil, mapTGError(err)
	}
	var user *tg.User
	if res != nil {
		if u, ok := res.User.(*tg.User); ok {
			user = u
		}
	}
	if user == nil {
		user, _ = client.Self(ctx)
	}
	if user == nil {
		return nil, errors.New("লগইন হয়েছে কিন্তু প্রোফাইল লোড করা যায়নি")
	}
	m.onAuthorized(ctx, client, user)
	return &AuthResult{OK: true, Step: "done", User: userInfoFromTG(user)}, nil
}

// Logout logs out of Telegram, removes the local session and restarts the client.
func (m *Manager) Logout(parent context.Context) error {
	ctx, client, cancel, err := m.apiContext(parent, 25*time.Second)
	if err == nil && client != nil {
		if _, lerr := client.API().AuthLogOut(ctx); lerr != nil {
			m.logf("লগআউট রিকোয়েস্ট: %v", lerr)
		}
		cancel()
	}
	_ = os.Remove(m.sessionPath())
	_ = os.Remove(m.sessionPath() + ".tmp")

	m.mu.Lock()
	m.authorized = false
	m.user = nil
	m.authStep = ""
	m.codeHint = ""
	m.phoneCodeHash = ""
	m.authPhone = ""
	m.needPassword = false
	m.lastError = ""
	m.backupStarted = false
	m.phase = "connecting"
	m.currentFile = ""
	m.currentUploaded = 0
	m.currentTotal = 0
	m.pendingFiles = 0
	m.pendingBytes = 0
	m.mu.Unlock()
	m.logf("লগআউট সম্পন্ন — সেশন মুছে ফেলা হয়েছে")
	m.persistConfig()
	m.requestRestart()
	return nil
}
