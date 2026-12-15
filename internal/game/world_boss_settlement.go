package game

import (
	"errors"
	"fmt"
	"log"
	"math"
	"math/rand"
	"sort"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/textfmt"
	"ccoff-abs-bot/internal/titles"
)

func settleWorldBoss(bot *tgbotapi.BotAPI, bossID string) {
	// Scheduled passes retry later rather than accumulating blocked goroutines.
	if !worldBossLiveRefreshMu.TryLock() {
		return
	}
	defer worldBossLiveRefreshMu.Unlock()
	now := time.Now()
	var event model.WorldBossEvent
	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		// Acquire the writer before reading the cutoff, and publish the claim
		// and its immutable deadline together before any final ABS requests.
		res := tx.Model(&model.WorldBossEvent{}).
			Where("boss_id = ? AND status IN ?", bossID, []string{"active", "settling"}).Update("status", "settling")
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		if err := tx.Where("boss_id = ?", bossID).First(&event).Error; err != nil {
			return err
		}
		if event.ListeningCutoffAt != nil {
			return nil
		}
		cutoff := minTime(now, event.EndAt)
		// Recover kills published by older versions before they could save a
		// cutoff. Their last live publication is the known kill observation.
		if event.IsKilled && event.LiveRefreshedAt != nil {
			cutoff = minTime(cutoff, *event.LiveRefreshedAt)
		}
		event.ListeningCutoffAt = &cutoff
		return tx.Model(&event).Update("listening_cutoff_at", cutoff).Error
	})
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			log.Printf("世界Boss结算认领失败: boss=%s err=%s", textfmt.FormatPlainValue(bossID), textfmt.FormatPlainError(err))
		}
		return
	}

	var participants []model.WorldBossParticipant
	if err := storage.DB.Where("boss_id = ?", bossID).Find(&participants).Error; err != nil {
		resetWorldBossToActive(bossID, err)
		return
	}
	event.MaxHP = calculateWorldBossMaxHP(len(participants))
	snapshotErrors := runListeningSyncBatch(len(participants), func(i int) error {
		p := &participants[i]
		var current model.User
		if err := storage.DB.Where("telegram_id = ?", p.UserID).First(&current).Error; err != nil {
			return err
		}
		if current.Status != "active" || p.AbsUserID == "" || current.AbsUserID != p.AbsUserID {
			return nil
		}
		_, _, err := worldBossListeningHours(p, event, p.AbsUserID, now)
		return err
	})

	rewardParticipants := make([]model.WorldBossParticipant, 0, len(participants))
	for i := range participants {
		p := &participants[i]

		var u model.User
		if err := storage.DB.Where("telegram_id = ?", p.UserID).First(&u).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				if err := clearWorldBossParticipantComputedDamage(*p, "user_not_found"); err != nil {
					resetWorldBossToActive(bossID, err)
					return
				}
				continue
			}
			resetWorldBossToActive(bossID, err)
			return
		}
		if u.Status != "active" || p.AbsUserID == "" || u.AbsUserID != p.AbsUserID {
			if err := clearWorldBossParticipantComputedDamage(*p, "binding_changed_or_unbound"); err != nil {
				resetWorldBossToActive(bossID, err)
				return
			}
			continue
		}

		if snapshotErrors[i] != nil || !p.ListeningSnapshot.Finalized {
			resetWorldBossToActive(bossID, fmt.Errorf("WORLD_BOSS_FINAL_SNAPSHOT_FAILED: %v", snapshotErrors[i]))
			return
		}
		provenHours := p.ListeningSnapshot.Seconds / 3600

		// Use current wall-clock time; the helper clamps the window to the event end time.
		maxDeltaHours := calculateWorldBossDamageWindowHours(*p, event, time.Now())
		damage, baseDamage, multiplier := calculateWorldBossDamage(provenHours, maxDeltaHours)
		damage, multiplier, err := ApplyWorldBossDamageBonusesChecked(p.UserID, baseDamage)
		if err != nil {
			resetWorldBossToActive(bossID, err)
			return
		}

		p.FinalHours = p.BaseHours + provenHours
		finalHours := p.FinalHours
		p.DeltaHours = provenHours
		if p.DeltaHours > maxDeltaHours {
			p.DeltaHours = maxDeltaHours
		}
		p.BaseDamage = baseDamage
		p.Multiplier = multiplier
		p.Damage = damage

		damageRes := storage.DB.Model(&model.WorldBossParticipant{}).
			Where("id = ? AND boss_id = ? AND user_id = ?", p.ID, bossID, p.UserID).
			Updates(map[string]interface{}{
				"final_hours": finalHours,
				"delta_hours": p.DeltaHours,
				"base_damage": baseDamage,
				"multiplier":  multiplier,
				"damage":      damage,
			})
		if damageRes.Error != nil {
			resetWorldBossToActive(bossID, damageRes.Error)
			return
		}
		if damageRes.RowsAffected == 0 {
			resetWorldBossToActive(bossID, fmt.Errorf("WORLD_BOSS_PARTICIPANT_DAMAGE_UPDATE_MISSED"))
			return
		}
		rewardParticipants = append(rewardParticipants, *p)
	}
	settledDamage, err := grantWorldBossRewards(&event, rewardParticipants)
	if err != nil {
		log.Printf("❌ 世界Boss奖励结算失败: boss=%s err=%s", textfmt.FormatPlainValue(bossID), textfmt.FormatPlainError(err))
		resetWorldBossToActive(bossID, err)
		return
	}

	if err := storage.DB.Where("boss_id = ?", bossID).First(&event).Error; err == nil {
		ensureWorldBossLiveBoard(bot, event)
	} else {
		log.Printf("⚠️ 世界Boss结算后事件重读失败: boss=%s err=%s", textfmt.FormatPlainValue(bossID), textfmt.FormatPlainError(err))
	}
	sendWorldBossSettlement(bot, event, event.IsKilled, settledDamage)
}

func clearWorldBossParticipantComputedDamage(p model.WorldBossParticipant, reason string) error {
	return clearWorldBossParticipantComputedDamageInTx(storage.DB, p, reason)
}

func clearWorldBossParticipantComputedDamageInTx(tx *gorm.DB, p model.WorldBossParticipant, reason string) error {
	if p.ID == 0 || p.BossID == "" {
		return fmt.Errorf("WORLD_BOSS_PARTICIPANT_INVALID")
	}
	res := tx.Model(&model.WorldBossParticipant{}).
		Where("id = ? AND boss_id = ? AND user_id = ?", p.ID, p.BossID, p.UserID).
		Updates(map[string]interface{}{
			"final_hours": p.BaseHours,
			"delta_hours": 0,
			"base_damage": 0,
			"multiplier":  0,
			"damage":      0,
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("WORLD_BOSS_PARTICIPANT_CLEAR_DAMAGE_MISSED")
	}
	log.Printf("world boss participant computed damage cleared: boss=%s user=%d reason=%s", textfmt.FormatPlainValue(p.BossID), p.UserID, textfmt.FormatPlainValue(reason))
	return nil
}

func resetWorldBossToActive(bossID string, reason error) {
	if reason != nil {
		log.Printf("⚠️ world boss settlement rolling back to active: boss=%s err=%s", textfmt.FormatPlainValue(bossID), textfmt.FormatPlainError(reason))
	}
	res := storage.DB.Model(&model.WorldBossEvent{}).
		Where("boss_id = ? AND status = ?", bossID, "settling").
		Update("status", "active")
	if res.Error != nil {
		log.Printf("⚠️ world boss settlement rollback failed: boss=%s err=%s", textfmt.FormatPlainValue(bossID), textfmt.FormatPlainError(res.Error))
		return
	}
	if res.RowsAffected == 0 {
		log.Printf("⚠️ world boss settlement rollback missed active reset: boss=%s", textfmt.FormatPlainValue(bossID))
	}
}

func preciseWorldBossDamage(p model.WorldBossParticipant) float64 {
	if p.Damage < 0 {
		return 0
	}
	return p.Damage
}

func worldBossParticipantRankLess(left model.WorldBossParticipant, right model.WorldBossParticipant) bool {
	if left.Damage != right.Damage {
		return left.Damage > right.Damage
	}
	leftDamage := preciseWorldBossDamage(left)
	rightDamage := preciseWorldBossDamage(right)
	if leftDamage != rightDamage {
		return leftDamage > rightDamage
	}
	if left.DeltaHours != right.DeltaHours {
		return left.DeltaHours > right.DeltaHours
	}
	return left.CreatedAt.Before(right.CreatedAt)
}

// allocateWorldBossDamagePool uses largest remainders so integer payouts conserve
// the pool. Equal remainders use user ID, independent of leaderboard order.
func allocateWorldBossDamagePool(participants []model.WorldBossParticipant, pool int) []int {
	shares := make([]int, len(participants))
	total := int64(0)
	weights := make([]int64, len(participants))
	indices := []int{}
	for i, p := range participants {
		if p.Damage >= worldBossValidDamage {
			// Stored Boss damage has two decimal places. Integer hundredths keep
			// mathematically equal remainders equal during payout.
			weights[i] = int64(math.Round(p.Damage * 100))
			total += weights[i]
			indices = append(indices, i)
		}
	}
	if total == 0 || pool <= 0 {
		return shares
	}
	remainders := make([]int64, len(participants))
	left := pool
	for _, i := range indices {
		numerator := int64(pool) * weights[i]
		shares[i] = int(numerator / total)
		remainders[i] = numerator % total
		left -= shares[i]
	}
	sort.Slice(indices, func(i, j int) bool {
		a, b := indices[i], indices[j]
		if remainders[a] != remainders[b] {
			return remainders[a] > remainders[b]
		}
		return participants[a].UserID < participants[b].UserID
	})
	for i := 0; i < left; i++ {
		shares[indices[i%len(indices)]]++
	}
	return shares
}

func newWorldBossRedPacket(packetID string, event model.WorldBossEvent, validCount int, now time.Time) model.RedPacket {
	targetChatID := event.ChatID
	if targetChatID == 0 && config.AppConfig != nil {
		targetChatID = config.AppConfig.NoticeGroupID
	}
	return model.RedPacket{
		NoticeChatID:     targetChatID,
		ID:               packetID,
		SenderID:         0,
		SenderName:       "世界Boss",
		TotalPoints:      validCount * worldBossRedPacketPointsPerPerson,
		Count:            validCount,
		LeftCount:        validCount,
		LeftPoints:       validCount * worldBossRedPacketPointsPerPerson,
		CreatedAt:        now,
		RefType:          "world_boss",
		RefID:            event.BossID,
		ClaimScope:       storage.RedPacketClaimScopeWorldBossParticipant,
		ClaimRuleVersion: storage.RedPacketWorldBossEffectiveClaimVersion,
	}
}

func createWorldBossRedPacketInTx(tx *gorm.DB, packet *model.RedPacket) error {
	if tx == nil || packet == nil {
		return fmt.Errorf("WORLD_BOSS_REDPACKET_INVALID")
	}
	packet.ID = textfmt.FormatPlainValue(packet.ID)
	packet.SenderName = textfmt.FormatPlainValue(packet.SenderName)
	packet.RefType = textfmt.FormatPlainValue(packet.RefType)
	packet.RefID = textfmt.FormatPlainValue(packet.RefID)
	packet.ClaimScope = textfmt.FormatPlainValue(packet.ClaimScope)
	res := tx.Create(packet)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("WORLD_BOSS_REDPACKET_CREATE_MISSED")
	}
	return nil
}

func grantWorldBossRewards(event *model.WorldBossEvent, participants []model.WorldBossParticipant) (float64, error) {
	totalDamage := 0.0

	// 击杀时的天道奖池 +10 注入必须与结算同事务、受 status='settling'→'settled'
	// 状态闸门保护，避免“已记结算但奖池注入因进程崩溃丢失”或后续重发结算
	// 消息导致重复注入。按项目锁序要求：先持 fusionPoolMutex，再开事务。
	err := storage.RunFusionPoolLockedTransaction(func(tx *gorm.DB) error {
		// Serialize binding validation and payouts with account deletion/recreation.
		if err := tx.Exec("UPDATE world_boss_events SET id = id WHERE boss_id = ?", event.BossID).Error; err != nil {
			return err
		}
		eligible := make([]model.WorldBossParticipant, 0, len(participants))
		for _, p := range participants {
			var bound int64
			if err := tx.Model(&model.User{}).Where("telegram_id = ? AND abs_user_id = ? AND abs_user_id <> '' AND status = ?", p.UserID, p.AbsUserID, "active").Count(&bound).Error; err != nil {
				return err
			}
			if bound != 1 {
				if err := clearWorldBossParticipantComputedDamageInTx(tx, p, "binding_changed_before_reward"); err != nil {
					return err
				}
				continue
			}
			eligible = append(eligible, p)
			totalDamage += p.Damage
		}
		participants = eligible
		sort.Slice(participants, func(i, j int) bool {
			return worldBossParticipantRankLess(participants[i], participants[j])
		})
		totalDamage = roundWorldBossDamage(totalDamage)
		killed := totalDamage >= float64(event.MaxHP)
		currentHP := math.Max(0, roundWorldBossDamage(float64(event.MaxHP)-totalDamage))
		event.IsKilled, event.CurrentHP = killed, currentHP
		event.ParticipantCount = len(participants)

		validCount := 0
		for _, p := range participants {
			if p.Damage >= worldBossValidDamage {
				validCount++
			}
		}
		pointShares := allocateWorldBossDamagePool(participants, validCount+12)
		contributionShares := allocateWorldBossDamagePool(participants, validCount*3+43)
		prestigeShares := allocateWorldBossDamagePool(participants, 6)

		if killed && validCount > 0 {
			packetID := "HB-WB-" + security.GenerateRandomCode(8)
			packet := newWorldBossRedPacket(packetID, *event, validCount, time.Now())
			if err := createWorldBossRedPacketInTx(tx, &packet); err != nil {
				return err
			}
		}

		for idx, p := range participants {
			if p.Damage < worldBossValidDamage || p.IsRewarded {
				continue
			}

			points := 0
			contribution := 0
			prestige := 0

			if killed {
				points = pointShares[idx]
				contribution = contributionShares[idx]
				prestige = prestigeShares[idx]
			} else {
				contribution += 1
				if idx == 0 {
					contribution += 3
				} else if idx == 1 {
					contribution += 2
				} else if idx == 2 {
					contribution += 1
				}
			}

			if points > 0 {
				if err := storage.ApplyPointDeltaInTx(
					tx,
					p.UserID,
					points,
					"world_boss_reward",
					fmt.Sprintf("世界Boss【%s】奖励，伤害 %.2f", worldBossPointDescriptionName(event.Name), p.Damage),
					"world_boss",
					event.BossID,
				); err != nil {
					return err
				}
			}

			if contribution > 0 || prestige > 0 {
				if err := awardWorldBossSectRewardTx(tx, p.UserID, contribution, prestige, event.BossID); err != nil {
					return err
				}
			}

			// 至宝掉落：斗王及以上的参与者按当前大境界概率掉落“突破到下一境”的至宝。
			// 斗帝已封顶、斗之气~斗灵无至宝，rollWorldBossTreasureDropInTx 内部会直接跳过。
			if err := rollWorldBossTreasureDropInTx(tx, p.UserID); err != nil {
				return err
			}

			res := tx.Model(&model.WorldBossParticipant{}).
				Where("id = ? AND is_rewarded = ?", p.ID, false).
				Updates(map[string]interface{}{
					"reward_points":       points,
					"reward_contribution": contribution,
					"reward_prestige":     prestige,
					"is_rewarded":         true,
				})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return fmt.Errorf("WORLD_BOSS_PARTICIPANT_REWARD_MARK_MISSED")
			}
		}

		if killed {
			ids := []int64{}
			for _, p := range participants {
				if p.Damage >= worldBossValidDamage {
					ids = append(ids, p.UserID)
				}
			}
			if err := spiritfire.AwardInTx(tx, "boss:"+event.BossID, ids, true, time.Now()); err != nil {
				return err
			}
		}
		settledAt := time.Now()
		res := tx.Model(&model.WorldBossEvent{}).
			Where("boss_id = ? AND status = ?", event.BossID, "settling").
			Updates(map[string]interface{}{
				"status":            "settled",
				"max_hp":            event.MaxHP,
				"current_hp":        currentHP,
				"is_killed":         killed,
				"participant_count": len(participants),
				"settled_at":        &settledAt,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return fmt.Errorf("WORLD_BOSS_STATUS_CHANGED")
		}

		// 击杀奖励：天道奖池 +10，与结算同事务提交，受状态闸门保护。
		if killed {
			if _, _, err := storage.AddPointsToFusionPoolInTx(tx, 10, event.ChatID); err != nil {
				return err
			}
		}

		return titles.RefreshBossTitleInTx(tx, settledAt)
	})
	return totalDamage, err
}

// rollWorldBossTreasureDropInTx 世界Boss结算时，按参与者当前大境界概率掉落对应“突破到下一境”的至宝。
// 无斗气档案、斗之气~斗灵（无至宝）、斗帝（已封顶）均可直接跳过；掉落累加入 Inventory。
func rollWorldBossTreasureDropInTx(tx *gorm.DB, userID int64) error {
	if tx == nil || userID == 0 {
		return nil
	}
	var cul model.Cultivation
	if err := tx.Where("user_id = ?", userID).First(&cul).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	treasure := CultivationTreasureNameForRealm(cul.MajorRealm)
	if treasure == "" {
		return nil
	}
	if rand.Intn(100) < cultivationTreasureDropRatePercent() {
		return GardenGrantInventoryInTx(tx, userID, treasure, 1)
	}
	return nil
}

func awardWorldBossSectRewardTx(tx *gorm.DB, userID int64, contribution int, prestige int, bossID string) error {
	var member model.SectMember
	if err := tx.Where("user_id = ?", userID).First(&member).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}

	if contribution > 0 {
		res := tx.Model(&model.SectMember{}).
			Where("id = ?", member.ID).
			Updates(map[string]interface{}{
				"contribution":        gorm.Expr("contribution + ?", contribution),
				"weekly_contribution": gorm.Expr("weekly_contribution + ?", contribution),
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return fmt.Errorf("WORLD_BOSS_SECT_MEMBER_REWARD_MISSED")
		}
	}

	if prestige > 0 {
		res := tx.Model(&model.Sect{}).
			Where("id = ?", member.SectID).
			UpdateColumn("prestige", gorm.Expr("prestige + ?", prestige))
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return fmt.Errorf("WORLD_BOSS_SECT_PRESTIGE_REWARD_MISSED")
		}
	}

	delta := contribution
	if delta == 0 {
		delta = prestige
	}

	var updatedMember model.SectMember
	if err := tx.Select("id", "contribution").
		Where("id = ?", member.ID).
		First(&updatedMember).Error; err != nil {
		return err
	}

	return createSectContributionLogInTx(tx, &model.SectContributionLog{
		SectID:       member.SectID,
		UserID:       userID,
		Delta:        delta,
		Reason:       fmt.Sprintf("世界Boss奖励：贡献 +%d，声望 +%d", contribution, prestige),
		RefType:      "world_boss",
		RefID:        bossID,
		BalanceAfter: updatedMember.Contribution,
	})
}
