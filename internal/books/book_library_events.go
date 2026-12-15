package books

import (
	"fmt"
	"log"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"ccoff-abs-bot/internal/abs"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/textfmt"
)

const (
	bookLibraryEventLookback     = 72 * time.Hour
	bookLibraryEventCollectEvery = 5 * time.Minute
)

var (
	bookLibraryEventMu       sync.Mutex
	bookLibraryEventLastScan time.Time
)

// StartBookLibraryEventCollector runs a background loop that periodically scans
// the ABS libraries and persists recent additions locally.
func StartBookLibraryEventCollector() {
	go func() {
		runBookLibraryEventScanSafely()
		ticker := time.NewTicker(bookLibraryEventCollectEvery)
		defer ticker.Stop()
		for range ticker.C {
			runBookLibraryEventScanSafely()
		}
	}()
	log.Println("✅ 求书入库事件采集器已启动：每 5 分钟持久化最近 ABS 新增书籍。")
}

func runBookLibraryEventScanSafely() {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("⚠️ 求书入库事件采集 panic，已恢复: panic=%s", textfmt.FormatPlainValue(r))
		}
	}()
	if !bookLibraryEventMu.TryLock() {
		return
	}
	defer bookLibraryEventMu.Unlock()
	if !bookLibraryEventLastScan.IsZero() && time.Since(bookLibraryEventLastScan) < bookLibraryEventCollectEvery/2 {
		return
	}
	bookLibraryEventLastScan = time.Now()
	if err := scanAndPersistBookLibraryEvents(time.Now()); err != nil {
		log.Printf("⚠️ 求书入库事件采集失败: %s", textfmt.FormatPlainError(err))
	}
}

func scanAndPersistBookLibraryEvents(now time.Time) error {
	if storage.DB == nil || abs.DefaultClient == nil {
		return fmt.Errorf("BOOK_LIBRARY_EVENT_NOT_READY")
	}
	if now.IsZero() {
		now = time.Now()
	}

	libraries, err := getAbsLibraries(abs.DefaultClient)
	if err != nil {
		return err
	}
	var candidates []BookAnnouncementCandidate
	if len(libraries) > 0 {
		candidates, err = scanRecentLibraryItems(abs.DefaultClient, libraries, bookLibraryEventLookback, now)
	}
	if saveErr := persistLibraryEvents(candidates, now); saveErr != nil {
		return saveErr
	}
	return err
}

func persistLibraryEvents(candidates []BookAnnouncementCandidate, now time.Time) error {
	events := make([]model.BookLibraryEvent, 0, len(candidates))
	for _, candidate := range candidates {
		events = append(events, model.BookLibraryEvent{
			ItemID: candidate.ItemID, LibraryID: candidate.LibraryID, LibraryName: candidate.LibraryName,
			Title: candidate.Title, Narrators: candidate.Narrators, RecentAt: candidate.RecentAt,
			Source: "scan", FirstSeenAt: now, UpdatedAt: now,
		})
	}
	if len(events) > 0 {
		if err := storage.DB.Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "item_id"}},
			// Background and on-demand scans can complete out of order.
			// UpdatedAt records the scan start, not the database write time.
			Where: clause.Where{Exprs: []clause.Expression{gorm.Expr(
				"updated_at IS NULL OR julianday(excluded.updated_at) >= julianday(updated_at)",
			)}},
			DoUpdates: clause.Assignments(map[string]interface{}{
				"library_id":   gorm.Expr("excluded.library_id"),
				"library_name": gorm.Expr("excluded.library_name"),
				"title":        gorm.Expr("excluded.title"),
				"narrators":    gorm.Expr("excluded.narrators"),
				"recent_at":    gorm.Expr("excluded.recent_at"),
				"source":       gorm.Expr("excluded.source"),
				// Preserve the first time the event was seen locally.
				"updated_at": gorm.Expr("excluded.updated_at"),
			}),
		}).CreateInBatches(&events, 50).Error; err != nil {
			return err
		}
	}
	// 清理太久以前的事件，避免表无限增长。
	cutoff := now.Add(-bookLibraryEventLookback)
	if err := storage.DB.Where("julianday(recent_at) < julianday(?)", cutoff).Delete(&model.BookLibraryEvent{}).Error; err != nil {
		log.Printf("⚠️ 清理过期求书入库事件失败: %s", textfmt.FormatPlainError(err))
	}
	return nil
}

func loadRecentBookLibraryEvents(limit int, now time.Time) ([]model.BookLibraryEvent, error) {
	if storage.DB == nil {
		return nil, fmt.Errorf("BOOK_LIBRARY_EVENT_DB_EMPTY")
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	var events []model.BookLibraryEvent
	// ABS timestamps may mix RFC3339 offsets and local Unix conversions.
	err := storage.DB.Where("julianday(recent_at) BETWEEN julianday(?) AND julianday(?)", now.Add(-bookLibraryEventLookback), now.Add(2*time.Minute)).
		Order("julianday(recent_at) DESC, id DESC").
		Limit(limit).
		Find(&events).Error
	return events, err
}

func mergeLibraryEvents(live []BookAnnouncementCandidate, events []model.BookLibraryEvent, scanStarted time.Time) []BookAnnouncementCandidate {
	positions := make(map[string]int, len(live))
	for i, c := range live {
		positions[c.ItemID] = i
	}
	for _, event := range events {
		if event.ItemID == "" || event.RecentAt.IsZero() {
			continue
		}
		candidate := BookAnnouncementCandidate{
			ItemID: event.ItemID, LibraryID: event.LibraryID, LibraryName: event.LibraryName,
			Title: event.Title, Narrators: event.Narrators, RecentAt: event.RecentAt,
		}
		if i, ok := positions[event.ItemID]; ok {
			// The collector may have completed a newer scan while this
			// request was waiting for another library.
			if event.UpdatedAt.After(scanStarted) {
				live[i] = candidate
			}
			continue
		}
		positions[event.ItemID] = len(live)
		live = append(live, candidate)
	}
	return live
}

// extractXmlyTitleHint attempts to extract a usable book-title hint from a
// Ximalaya URL. It is deliberately conservative: if no useful text can be
// found it returns "". The main use is to help rank stored ABS events, not to
// be treated as authoritative metadata.
func extractXmlyTitleHint(rawURL string) string {
	link, valid := ValidateXmlyLink(rawURL)
	if !valid {
		return ""
	}
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	// Album paths contain an ID, not a title (including the .html suffix).
	return strings.TrimSpace(u.Query().Get("title"))
}

func normalizeBookTitleForMatch(s string) string {
	s = strings.TrimSpace(textfmt.FormatDiagnosticTextForDisplay(s))
	s = strings.ToLower(s)
	// Keep Chinese/letters/numbers; collapse separators and spaces for loose matching.
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func bookTitleMatchesHint(bookTitle string, hint string) bool {
	a := normalizeBookTitleForMatch(bookTitle)
	b := normalizeBookTitleForMatch(hint)
	if a == "" || b == "" {
		return false
	}
	return strings.Contains(a, b) || strings.Contains(b, a)
}

func sortBookAnnouncementCandidatesByRequestHint(candidates []BookAnnouncementCandidate, hint string) {
	if hint == "" || len(candidates) <= 1 {
		return
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		li := bookTitleMatchesHint(candidates[i].Title, hint)
		lj := bookTitleMatchesHint(candidates[j].Title, hint)
		if li != lj {
			return li
		}
		return candidates[i].RecentAt.After(candidates[j].RecentAt)
	})
}
