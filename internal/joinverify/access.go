package joinverify

import (
	"context"
	"log"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/textfmt"
)

const (
	// Reading a pass never extends its hard expiry. Give recently active
	// users a short window for background renewal before the next live gate.
	accessLifetime  = 24 * time.Hour
	refreshInterval = accessLifetime - 15*time.Minute
	refreshActivity = 3 * time.Hour
	refreshRetry    = 5 * time.Minute
)

// Only successful verifications are reusable. Restarting the bot or changing
// its channel creates a new Service and requires a new live check.
type accessPass struct {
	checked, next, used time.Time
}

func (s *Service) remember(id int64) {
	now := s.now()
	s.accessMu.Lock()
	defer s.accessMu.Unlock()
	if !s.checking[id] {
		return
	}
	s.passes[id] = &accessPass{checked: now, next: now.Add(refreshInterval), used: now}
}

// InvalidateMemberUpdate also covers events temporarily spooled before Enqueue.
func (s *Service) InvalidateMemberUpdate(e *tgbotapi.ChatMemberUpdated) {
	if e == nil || e.NewChatMember.User == nil || (e.Chat.ID != s.groupID && e.Chat.ID != s.channelID) {
		return
	}
	if e.Chat.ID == s.groupID && e.From.ID == s.botID && sdkPresent(e.NewChatMember) {
		return
	}
	id := e.NewChatMember.User.ID
	s.accessMu.Lock()
	defer s.accessMu.Unlock()
	delete(s.checking, id)
	delete(s.passes, id)
}

func (s *Service) invalidate(id int64) {
	s.accessMu.Lock()
	defer s.accessMu.Unlock()
	delete(s.passes, id)
}

func (s *Service) verified(id int64) bool {
	now := s.now()
	s.accessMu.Lock()
	defer s.accessMu.Unlock()
	p := s.passes[id]
	if p == nil || !now.Before(p.checked.Add(accessLifetime)) {
		delete(s.passes, id)
		return false
	}
	p.used = now
	return true
}

// Keep read-only probes off the event worker and user locks. One worker
// serializes lookups, including when many passes become due at once.
func (s *Service) runRefresh(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for id, p := range s.duePasses() {
				if ctx.Err() != nil {
					return
				}
				s.refreshPass(id, p)
			}
		}
	}
}

func (s *Service) duePasses() map[int64]*accessPass {
	now := s.now()
	due := make(map[int64]*accessPass)
	s.accessMu.Lock()
	defer s.accessMu.Unlock()
	for id, p := range s.passes {
		if !now.Before(p.checked.Add(accessLifetime)) {
			delete(s.passes, id)
		} else if !now.Before(p.next) && now.Sub(p.used) < refreshActivity {
			due[id] = p
		}
	}
	return due
}

func (s *Service) refreshPass(id int64, p *accessPass) {
	// Earlier probes in the batch may have taken us past the deadline.
	s.accessMu.Lock()
	current := s.passes[id] == p && s.now().Before(p.checked.Add(accessLifetime))
	s.accessMu.Unlock()
	if !current {
		return
	}
	g, err := s.getMember(s.groupID, id)
	valid := g.present()
	if err == nil && valid && !g.admin() {
		var c member
		c, err = s.getMember(s.channelID, id)
		valid = c.present()
	}
	if err != nil {
		log.Printf("入群验证后台复查失败: user=%d err=%s", id, textfmt.FormatTelegramSendError(err))
	}
	now := s.now()
	s.accessMu.Lock()
	defer s.accessMu.Unlock()
	// A member event or a new verification supersedes the probe in flight.
	if s.passes[id] != p {
		return
	}
	switch {
	case !now.Before(p.checked.Add(accessLifetime)):
		delete(s.passes, id)
	case err != nil:
		p.next = now.Add(refreshRetry)
	case !valid:
		delete(s.passes, id)
	default:
		p.checked = now
		p.next = now.Add(refreshInterval)
	}
}
