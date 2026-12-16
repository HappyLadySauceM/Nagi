package infrastructure

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

func episodeOrder(s domain.Signal) int {
	if s.Action == "episode" && s.Trait == "结果" {
		return 2
	}
	if s.Action == "episode" && s.Trait != "问题" {
		return 1
	}
	return 0
}

func safeStep(body, detail, topic string) bool {
	return strings.TrimSpace(detail) != "" && len([]rune(detail)) <= 120 && strings.Contains(body, detail) && !credentialEvidence.MatchString(body) && !confidential.MatchString(body+topic)
}

// Bind each step to a specific live problem. Observation UUIDs survive file transfers.
// 用可随导入导出保留的观察 ID 关联具体问题，避免同名话题串线。
func episodeTrait(ctx context.Context, tx *db.Tx, b domain.ExtractionBatch, s domain.Signal, m domain.ExtractionSourceMessage) (string, error) {
	if !safeStep(m.Text, s.Detail, s.Topic) {
		return "", nil
	}
	if s.Trait == "问题" {
		if s.Root != m.ID || !slices.Contains([]string{"游戏", "项目", "现实"}, s.Scene) || strings.TrimSpace(s.Topic) == "" || s.Topic == "未知" || len([]rune(s.Topic)) > 40 || strings.ContainsAny(s.Topic, "\r\n:：") {
			return "", nil
		}
		return s.Scene + "：" + s.Topic + "：问题", nil
	}
	if s.Root <= 0 || s.Root >= m.ID || !slices.Contains([]string{"建议", "尝试", "结果"}, s.Trait) {
		return "", nil
	}
	var id, trait string
	var owner int64
	err := tx.QueryRow(ctx, `SELECT o.id::text,o.trait,o.user_id FROM memory_observations o JOIN memory_observation_sources x ON x.observation_id=o.id
 JOIN (`+socialSources+`) src ON src.id=x.message_id AND src.sender_id=o.user_id AND src.conversation_id=o.conversation_id AND src.event_id=o.event_id
 WHERE o.bot_id=$1 AND o.conversation_id=$2 AND o.event_id=$3 AND x.message_id=$4 AND o.state='active' AND o.dimension='情景记忆' AND o.trait LIKE '%：问题'
 AND (SELECT count(*) FROM memory_observation_sources y JOIN memory_observations z ON y.observation_id=z.id WHERE y.message_id=$4 AND z.dimension='情景记忆' AND z.state='active')=1`, b.Scope.BotID, b.Scope.ConversationID, b.Scope.AuthorizationEventID, s.Root).Scan(&id, &trait, &owner)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if owner != m.SenderID && s.Trait != "建议" {
		return "", nil
	}
	return strings.TrimSuffix(trait, "问题") + s.Trait + "：" + id, nil
}

const episodeSQL = `WITH steps AS MATERIALIZED (
 SELECT o.id::text AS oid,s.id AS source,o.trait,o.detail,CASE WHEN x.retained_platform_id IS NULL THEN s.body ELSE o.detail END AS body,s.sender_id AS actor,o.revision,
 coalesce((SELECT nullif(trim(coalesce(nullif(g.card,''),g.nickname)),'') FROM group_members g WHERE s.kind='group' AND g.group_id=s.target_id AND g.bot_id=s.bot_id AND g.user_id=s.sender_id LIMIT 1),'群友') AS name
 FROM memory_observations o JOIN memory_observation_sources x ON x.observation_id=o.id
 JOIN (` + observationSources + `) s ON s.id=x.message_id AND s.sender_id=o.user_id AND s.conversation_id=o.conversation_id AND s.event_id=o.event_id AND s.bot_id=o.bot_id
 WHERE o.bot_id=$1 AND o.conversation_id=$2 AND s.id<$3 AND o.dimension='情景记忆' AND o.state='active'
 AND NOT EXISTS(SELECT FROM memories m LEFT JOIN memory_shared_preferences p ON p.memory_id=m.memory_id WHERE m.source_message_id=s.id AND (p.disabled OR EXISTS(SELECT FROM memory_consent_grants c WHERE c.memory_id=m.memory_id AND c.revoked_at IS NOT NULL)))
 ORDER BY s.id DESC,o.id LIMIT 512)
 SELECT coalesce(json_agg(steps ORDER BY source,oid),'[]') FROM steps`

func episodes(ctx context.Context, query impressionQuery, q contracts.PersonQuery, user int64) ([]contracts.PersonValue, error) {
	var raw []byte
	if err := query(ctx, episodeSQL, q.BotID, q.ConversationID, q.TriggerID).Scan(&raw); err != nil {
		return nil, err
	}
	var steps []struct {
		OID, Trait, Detail, Body, Name string
		Source, Actor                  int64
	}
	if err := json.Unmarshal(raw, &steps); err != nil {
		return nil, err
	}
	roots := map[string]int{}
	var values []contracts.PersonValue
	for _, s := range steps {
		parts := strings.Split(s.Trait, "：")
		if len(parts) < 3 || !safeStep(s.Body, s.Detail, parts[1]) {
			continue
		}
		if len(parts) == 3 && parts[2] == "问题" && s.Actor == user {
			roots[s.OID] = len(values)
			values = append(values, contracts.PersonValue{Source: s.Source, Category: "情景：" + parts[0] + "：" + parts[1], Value: "本人遇到：" + s.Detail})
			continue
		}
		if len(parts) != 4 {
			continue
		}
		i, ok := roots[parts[3]]
		if !ok || !strings.HasPrefix(values[i].Category, "情景："+parts[0]+"：") || !slices.Contains([]string{"建议", "尝试", "结果"}, parts[2]) {
			continue
		}
		who := "本人"
		if s.Actor != user {
			if parts[2] != "建议" {
				continue
			}
			who = s.Name
			if confidential.MatchString(who) || len([]rune(who)) > 24 {
				who = "群友"
			}
		}
		values[i].Value += fmt.Sprintf("；%s%s：%s", who, parts[2], s.Detail)
	}
	slices.Reverse(values)
	return values, nil
}

// Retire the root stage only when a verified result carries a single matching update.
// 当事人反馈结果且新旧属性唯一对应时，淘汰问题发生时的阶段。
func supersedeProblemStage(ctx context.Context, tx *db.Tx, b domain.ExtractionBatch, s domain.Signal, user int64) error {
	_, err := tx.Exec(ctx, `WITH stages AS (
 SELECT o.id,o.trait,x.message_id,split_part(lower(o.trait),'：',3) AS attribute
 FROM memory_observations o JOIN memory_observation_sources x ON x.observation_id=o.id
 WHERE o.bot_id=$1 AND o.conversation_id=$2 AND o.event_id=$3 AND o.user_id=$4
 AND x.message_id IN ($5,$6) AND o.dimension='阶段状态' AND o.state='active'),
 matches AS (
 SELECT prior.id FROM stages prior JOIN stages fresh
 ON lower(split_part(prior.trait,'：',1))=lower(split_part(fresh.trait,'：',1))
 AND lower(split_part(prior.trait,'：',2))=lower(split_part(fresh.trait,'：',2))
 AND least(length(prior.attribute),length(fresh.attribute))>=2
 AND (starts_with(prior.attribute,fresh.attribute) OR starts_with(fresh.attribute,prior.attribute))
 WHERE prior.message_id=$5 AND fresh.message_id=$6)
 UPDATE memory_observations SET state='superseded',revision=revision+1
 WHERE id IN(SELECT id FROM matches) AND (SELECT count(*) FROM matches)=1`,
		b.Scope.BotID, b.Scope.ConversationID, b.Scope.AuthorizationEventID, user, s.Root, s.Source)
	return err
}
