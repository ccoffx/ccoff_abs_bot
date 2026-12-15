package game

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
)

func sectSecretRealmPointRateForProfile(profile SectSecretRealmProfileConfig) float64 {
	if normalizeSectSecretRealmProfileKey(profile.Key) == sectSecretRealmProfileHigh {
		return sectSecretRealmHighPointRate
	}
	return sectSecretRealmNormalPointRate
}

func sectSecretRealmPointRealmBonusForProfile(majorRealm int, profile SectSecretRealmProfileConfig) int {
	if majorRealm < 0 {
		majorRealm = 0
	}

	if normalizeSectSecretRealmProfileKey(profile.Key) == sectSecretRealmProfileHigh {
		switch {
		case majorRealm >= 5:
			return 9
		case majorRealm >= 4:
			return 7
		case majorRealm >= 3:
			return 5
		case majorRealm >= 2:
			return 3
		default:
			return 0
		}
	}

	switch {
	case majorRealm >= 5:
		return 5
	case majorRealm >= 4:
		return 4
	case majorRealm >= 3:
		return 3
	case majorRealm >= 2:
		return 2
	case majorRealm >= 1:
		return 1
	default:
		return 0
	}
}

func calculateSectSecretRealmRewardPointsForProfile(deltaHours float64, majorRealm int, profile SectSecretRealmProfileConfig) int {
	if deltaHours+0.000001 < profile.MinDeltaHours {
		return 0
	}

	points := int(math.Floor(deltaHours*sectSecretRealmPointRateForProfile(profile))) +
		sectSecretRealmPointRealmBonusForProfile(majorRealm, profile)
	if points < 1 {
		points = 1
	}
	if points > profile.MaxRewardPoints {
		points = profile.MaxRewardPoints
	}
	return points
}

func calculateSectSecretRealmRewardsForProfile(deltaHours float64, majorRealm int, profile SectSecretRealmProfileConfig) (points int, contribution int, prestige int) {
	if deltaHours+0.000001 < profile.MinDeltaHours {
		return 0, 0, 0
	}

	multiplier := SectSecretRealmRewardMultiplierForProfile(majorRealm, profile)
	points = calculateSectSecretRealmRewardPointsForProfile(deltaHours, majorRealm, profile)
	contribution = applySectSecretRealmRewardMultiplier(int(math.Floor(deltaHours*3)), multiplier.ContributionPercent)
	prestige = applySectSecretRealmRewardMultiplier(int(math.Floor(deltaHours)), multiplier.PrestigePercent)

	if contribution < 1 {
		contribution = 1
	}

	if contribution > profile.MaxContribution {
		contribution = profile.MaxContribution
	}
	if prestige > profile.MaxPrestige {
		prestige = profile.MaxPrestige
	}

	return points, contribution, prestige
}

func grantSectSecretRealmRewards(event model.SectSecretRealmEvent, participants []model.SectSecretRealmParticipant) error {
	totalDeltaHours := 0.0
	totalPoints := 0
	totalContribution := 0
	totalPrestige := 0
	totalDrops := 0
	rewardedCount := 0
	rewardedIDs := []int64{}

	return storage.DB.Transaction(func(tx *gorm.DB) error {
		// Serialize the final membership decision with leave/kick transactions.
		if err := tx.Exec("UPDATE sects SET id = id WHERE id = ?", event.SectID).Error; err != nil {
			return err
		}
		if event.GuardianUserID != 0 && event.GuardianBonusPercent > 0 {
			guardianEligible := false
			for _, p := range participants {
				if p.UserID != event.GuardianUserID {
					continue
				}
				var err error
				guardianEligible, err = activityLiveParticipantEligible(tx, p.UserID, p.AbsUserID, event.SectID)
				if err != nil {
					return err
				}
				break
			}
			if !guardianEligible {
				// All participants' rewards depend on this guardian. Retry the
				// calculation from frozen snapshots before paying anyone.
				return fmt.Errorf("SECT_SECRET_REALM_GUARDIAN_CHANGED_BEFORE_REWARD")
			}
		}
		for _, p := range participants {
			if p.IsRewarded {
				continue
			}
			var member model.SectMember
			if err := tx.First(&member, "sect_id = ? AND user_id = ?", event.SectID, p.UserID).Error; err != nil {
				if !errors.Is(err, gorm.ErrRecordNotFound) {
					return err
				}
				if err := clearSectSecretRealmParticipantComputedRewardInTx(tx, p, "left_sect_before_reward"); err != nil {
					return err
				}
				continue
			}
			var bound int64
			if err := tx.Model(&model.User{}).Where("telegram_id = ? AND abs_user_id = ? AND abs_user_id <> '' AND status = ?", p.UserID, p.AbsUserID, "active").Count(&bound).Error; err != nil {
				return err
			}
			if bound != 1 {
				if err := clearSectSecretRealmParticipantComputedRewardInTx(tx, p, "binding_changed_before_reward"); err != nil {
					return err
				}
				continue
			}

			if p.DeltaHours <= 0 && p.RewardPoints <= 0 && p.RewardContribution <= 0 && p.RewardPrestige <= 0 && p.RewardDropQuantity <= 0 {
				continue
			}

			res := tx.Model(&model.SectSecretRealmParticipant{}).
				Where("id = ? AND is_rewarded = ?", p.ID, false).
				Update("is_rewarded", true)

			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				continue
			}

			if p.RewardPoints > 0 {
				if err := storage.ApplyPointDeltaInTx(
					tx,
					p.UserID,
					p.RewardPoints,
					"sect_secret_realm_reward",
					fmt.Sprintf("宗门秘境【%s】奖励，新增净修为 %.1f 小时", sectSecretRealmPointDescriptionName(event.Name), p.DeltaHours),
					"sect_secret_realm",
					event.RealmID,
				); err != nil {
					return err
				}
			}

			if p.RewardContribution > 0 {
				res := tx.Model(&model.SectMember{}).
					Where("sect_id = ? AND user_id = ?", event.SectID, p.UserID).
					Updates(map[string]interface{}{
						"contribution":        gorm.Expr("contribution + ?", p.RewardContribution),
						"weekly_contribution": gorm.Expr("weekly_contribution + ?", p.RewardContribution),
					})
				if res.Error != nil {
					return res.Error
				}
				if res.RowsAffected == 0 {
					return fmt.Errorf("SECT_SECRET_REALM_CONTRIBUTION_REWARD_MISSED")
				}
			}

			if p.RewardPrestige > 0 {
				res := tx.Model(&model.Sect{}).
					Where("id = ?", event.SectID).
					UpdateColumn("prestige", gorm.Expr("prestige + ?", p.RewardPrestige))
				if res.Error != nil {
					return res.Error
				}
				if res.RowsAffected == 0 {
					return fmt.Errorf("SECT_SECRET_REALM_PRESTIGE_REWARD_MISSED")
				}
			}

			if strings.TrimSpace(p.RewardDropItem) != "" && p.RewardDropQuantity > 0 {
				if err := GardenGrantInventoryInTx(tx, p.UserID, p.RewardDropItem, p.RewardDropQuantity); err != nil {
					return err
				}
			}

			var updatedMember model.SectMember
			if err := tx.Select("id", "contribution").
				Where("sect_id = ? AND user_id = ?", event.SectID, p.UserID).
				First(&updatedMember).Error; err != nil {
				if !errors.Is(err, gorm.ErrRecordNotFound) {
					return err
				}
			}

			if p.RewardContribution > 0 || p.RewardPrestige > 0 {
				if err := createSectContributionLogInTx(tx, &model.SectContributionLog{
					SectID:       event.SectID,
					UserID:       p.UserID,
					Delta:        p.RewardContribution,
					Reason:       fmt.Sprintf("宗门秘境奖励：贡献 +%d，声望 +%d", p.RewardContribution, p.RewardPrestige),
					RefType:      "sect_secret_realm",
					RefID:        event.RealmID,
					BalanceAfter: updatedMember.Contribution,
				}); err != nil {
					return err
				}
			}

			totalDeltaHours += p.DeltaHours
			totalPoints += p.RewardPoints
			totalContribution += p.RewardContribution
			totalPrestige += p.RewardPrestige
			totalDrops += p.RewardDropQuantity
			rewardedCount++
			if p.RewardPoints > 0 {
				rewardedIDs = append(rewardedIDs, p.UserID)
			}
		}

		if event.ProfileKey == sectSecretRealmProfileHigh {
			if err := spiritfire.AwardInTx(tx, "realm:"+event.RealmID, rewardedIDs, false, time.Now()); err != nil {
				return err
			}
		}
		settledAt := time.Now()

		res := tx.Model(&model.SectSecretRealmEvent{}).
			Where("realm_id = ?", event.RealmID).
			Updates(map[string]interface{}{
				"status":                    "settled",
				"participant_count":         event.ParticipantCount,
				"total_delta_hours":         totalDeltaHours,
				"total_reward_points":       totalPoints,
				"total_reward_contribution": totalContribution,
				"total_reward_prestige":     totalPrestige,
				"total_reward_drops":        totalDrops,
				"guardian_user_id":          event.GuardianUserID,
				"guardian_name":             event.GuardianName,
				"guardian_major_realm":      event.GuardianMajorRealm,
				"guardian_minor_realm":      event.GuardianMinorRealm,
				"guardian_bonus_percent":    event.GuardianBonusPercent,
				"settled_at":                &settledAt,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return fmt.Errorf("SECT_SECRET_REALM_EVENT_SETTLE_MISSED")
		}
		return nil
	})
}
