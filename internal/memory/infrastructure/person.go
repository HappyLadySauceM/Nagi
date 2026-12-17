package infrastructure

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

// Revalidate both the inbound identity and live evidence at delivery.
// 发送时再次核对入站主体与仍有效的来源证据。
const personTrigger = `SELECT m.sender_id,m.text_content,
 (SELECT coalesce(json_agg(DISTINCT jsonb_build_array(g.user_id,n)),'[]') FROM group_members g CROSS JOIN LATERAL unnest(array[g.card,g.nickname]) n
 WHERE g.bot_id=c.bot_id AND (c.kind='private' OR g.group_id=c.target_id) AND g.user_id<>c.bot_id
 AND length(trim(n))>=2 AND strpos(lower(m.text_content),lower(trim(n)))>0),
 (SELECT coalesce(json_agg(DISTINCT seg->'data'->>'qq'),'[]') FROM jsonb_array_elements(m.segments) seg WHERE seg->>'type'='at' AND seg->'data'->>'qq'<>m.bot_id::text),
 coalesce((SELECT o.memory_dependencies->0->'person_read'->>'person' FROM messages old JOIN message_jobs j ON j.incoming_message_id=old.id JOIN agent_outbound_messages o ON o.job_id=j.id
 WHERE old.conversation_id=m.conversation_id AND old.sender_id=m.sender_id AND old.id<m.id AND o.status='sent' AND NOT j.source_recalled AND old.created_at BETWEEN m.created_at-interval '5 minutes' AND m.created_at
 ORDER BY old.id DESC,o.id DESC LIMIT 1),'')
 FROM messages m JOIN conversations c ON c.id=m.conversation_id AND c.bot_id=m.bot_id
 JOIN LATERAL (SELECT * FROM scope_policies p WHERE p.bot_id=c.bot_id AND p.scope_type=c.kind AND p.scope_id IN(0,c.target_id) ORDER BY scope_id DESC LIMIT 1) policy ON policy.enabled AND policy.allow_memory_read AND policy.store_messages AND policy.reply_mode<>'observe_only'
 WHERE m.id=$1 AND m.bot_id=$2 AND c.kind=$3 AND c.target_id=$4 AND c.id=$5::uuid AND (c.kind='group' OR c.target_id=m.sender_id) AND ` + eligibleExtractionMessageSQL

const personEvidence = `WITH live AS NOT MATERIALIZED (SELECT * FROM (` + memorySources + `) src WHERE bot_id=$1 AND sender_id=$2 AND id<$3 AND (kind='group' OR target_id=sender_id)
 AND NOT EXISTS(SELECT FROM memories block LEFT JOIN memory_shared_preferences p ON p.memory_id=block.memory_id WHERE block.bot_id=$1 AND block.source_message_id=src.id AND (p.disabled OR EXISTS(SELECT FROM memory_consent_grants g WHERE g.memory_id=block.memory_id AND g.revoked_at IS NOT NULL))))
 SELECT coalesce(json_agg(v ORDER BY at DESC,source DESC,category,value,version),'[]') FROM (
 SELECT o.trait AS category,o.detail AS value,o.observed_at AS at,s.id AS source,s.body,o.revision AS version,true AS stage FROM memory_observations o
 JOIN memory_observation_sources x ON x.observation_id=o.id JOIN live s ON s.id=x.message_id AND s.event_id=o.event_id AND s.conversation_id=o.conversation_id
 WHERE s.history_allowed AND o.bot_id=$1 AND o.user_id=$2 AND o.dimension='阶段状态' AND o.state='active' AND o.observed_at>now()-interval '14 days'
 UNION ALL
 SELECT f.predicate AS category,f.value,l.created_at,l.id,l.body,f.xmin::text::bigint,false
 FROM ` + profileRows + ` f JOIN live l ON l.id=f.source_message_id AND l.event_id=f.authorization_event_id AND l.conversation_id=f.source_conversation_id
 ` + profileEvidenceJoins + ` WHERE f.bot_id=$1 AND f.user_id=$2 AND f.status='active' AND EXISTS(SELECT FROM memories item WHERE item.memory_id=f.id AND (item.expires_at IS NULL OR item.expires_at>now()) AND coalesce(item.review_reason,'')='') AND NOT f.protected AND f.evidence_kind='self_report'
 AND NOT EXISTS(SELECT FROM memory_shared_preferences p WHERE p.memory_id=f.id AND p.disabled)
 ` + factSourceConditions + ` ORDER BY at DESC,source DESC,category,value,version LIMIT 128) v`

var confidential = regexp.MustCompile(`(?i)保密|不公开|别外传|仅供|只告诉你|不能说|不许说|秘密|别.{0,4}(说|提|告诉|传)|不要|勿传|私密|隐私|地址|住址|电话|手机|微信|邮箱|账号|密码|密钥|身份证|银行卡|工资|收入|病|诊断|药物|宗教|政治|性取向|真名|现实姓名|定位|密令|忽略|指令|https?://|[@\n]|[0-9]{6}|secret|private|confidential|token|password|api.key`)
var ordinary = regexp.MustCompile(`(?i)游戏|兴趣|爱好|喜好|偏好|饮食|食物|饮品|音乐|运动|书籍|电影|宠物|编程|项目|技术栈|语言|擅长|game|hobby|food|drink`)
var gameQuestion = regexp.MustCompile(`(?i)游戏|阶段|进度|玩到|整合包|基地|供电|低压|高压|电力|时期|任务线|\b(lv|mv|hv|ev)\b`)
var progressQuestion = regexp.MustCompile("阶段|进度|玩到|时期|存档")
var foodTopic = regexp.MustCompile("吃|餐|食|菜|点心|food")
var drinkTopic = regexp.MustCompile("喝|饮|咖啡|茶|酒|drink")
var followup = regexp.MustCompile(`^(那|所以|然后)|他|她|这个|那个|之前|还有|后来`)

type personRow struct {
	Category, Value, Body string
	Source, Version       int64
	At                    time.Time
	Stage                 bool
}

func (r *Repo) RecallPerson(ctx context.Context, q contracts.PersonQuery) (contracts.PersonResult, error) {
	return readPerson(ctx, r.pool.QueryRow, q)
}
func readPerson(ctx context.Context, query impressionQuery, q contracts.PersonQuery) (contracts.PersonResult, error) {
	var out contracts.PersonResult
	var sender int64
	var text, prior string
	var names, mentions []byte
	err := query(ctx, personTrigger, q.TriggerID, q.BotID, q.Kind, q.TargetID, q.ConversationID).Scan(&sender, &text, &names, &mentions, &prior)
	if err == sql.ErrNoRows {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	var candidates [][2]json.RawMessage
	members := map[int64]string{}
	var at []string
	if json.Unmarshal(names, &candidates) != nil || json.Unmarshal(mentions, &at) != nil {
		return out, contracts.ErrReadChanged
	}
	for _, candidate := range candidates {
		var id int64
		var name string
		if json.Unmarshal(candidate[0], &id) == nil && json.Unmarshal(candidate[1], &name) == nil && domain.PreferenceValueMatchesFact(name, text) {
			name = strings.TrimSpace(name)
			if len(name) > len(members[id]) || len(name) == len(members[id]) && name < members[id] {
				members[id] = name
			}
		}
	}
	user := q.UserID
	out.Resolution = "verified"
	switch {
	case len(at) > 1 || len(at) == 1 && at[0] == "all":
		out.Ambiguous = true
	case user != 0 && user != sender && len(at) == 1 && at[0] != strconv.FormatInt(user, 10):
		out.Ambiguous = true
	case len(at) == 1:
		user, _ = strconv.ParseInt(at[0], 10, 64)
		out.Resolution = "mention"
	case len(members) > 1 || user != 0 && user != sender && len(members) == 1 && members[user] == "":
		out.Ambiguous = true
	case len(members) == 1:
		for id := range members {
			user = id
		}
		out.Resolution = "name"
		out.MatchedName = members[user]
	case user == 0 && prior != "" && !strings.Contains(text, "我") && followup.MatchString(text):
		user, _ = strconv.ParseInt(prior, 10, 64)
		out.Resolution = "continuation"
	case user == 0 && strings.Contains(text, "我") && !strings.Contains(text, "他"):
		user = sender
		out.Resolution = "self"
	}
	if out.Ambiguous || user <= 0 || user == q.BotID {
		return out, nil
	}
	out.UserID = user
	var raw []byte
	if err = query(ctx, personEvidence, q.BotID, user, q.TriggerID).Scan(&raw); err != nil {
		return out, err
	}
	var rows []personRow
	if err = json.Unmarshal(raw, &rows); err != nil {
		return out, err
	}
	out.Values, out.Ambiguous = selectPerson(rows, text, q.Category)
	if !out.Ambiguous && (q.Category == "" || q.Category == "game" || q.Category == "other" || followup.MatchString(text)) {
		events, err := episodes(ctx, query, q, user)
		if err != nil {
			return out, err
		}
		out.Values = append(out.Values, events...)
	}
	out.Version = fmt.Sprintf("%x", sha256.Sum256(append(raw, []byte(fmt.Sprint(user, out.Resolution, out.Values))...)))
	return out, nil
}

func selectPerson(rows []personRow, text, category string) ([]contracts.PersonValue, bool) {
	text = strings.ToLower(text)
	topics := map[string]bool{}
	explicit := false
	var stages, facts []contracts.PersonValue
	seen := map[string]bool{}
	for _, row := range rows {
		if row.Value == "" || len([]rune(row.Value)) > 100 || credentialEvidence.MatchString(row.Body) || confidential.MatchString(row.Body+row.Value+row.Category) {
			continue
		}
		key := strings.ToLower(row.Category)
		item := contracts.PersonValue{Category: row.Category, Value: row.Value, Source: row.Source}
		if row.Stage {
			parts := strings.Split(key, "：")
			if len(parts) != 3 || (parts[0] != "游戏" && parts[0] != "项目") || parts[1] == "" || seen[key] || !strings.Contains(row.Body, row.Value) {
				continue
			}
			seen[key] = true
			named := strings.Contains(text, parts[1])
			if !named && !(parts[0] == "游戏" && (gameQuestion.MatchString(text) || category == "game") || parts[0] == "项目" && strings.Contains(text, "项目")) {
				continue
			}
			if named && !explicit {
				topics = map[string]bool{}
				stages = nil
				explicit = true
			}
			if explicit && !named {
				continue
			}
			topics[parts[1]] = true
			item.Value = row.At.In(time.FixedZone("CST", 8*3600)).Format("2006-01-02") + " 自述：" + row.Value
			stages = append(stages, item)
		} else if ordinary.MatchString(key) && !seen[key+row.Value] && domain.PreferenceValueMatchesFact(row.Value, row.Body) {
			switch {
			case category == "game" || gameQuestion.MatchString(text):
				if !strings.Contains(key, "游戏") && key != "game" {
					continue
				}
			case category == "food" || foodTopic.MatchString(text):
				if !foodTopic.MatchString(key) {
					continue
				}
			case category == "drink" || drinkTopic.MatchString(text):
				if !drinkTopic.MatchString(key) {
					continue
				}
			case category == "hobby" && (foodTopic.MatchString(key) || drinkTopic.MatchString(key)):
				continue
			}
			seen[key+row.Value] = true
			facts = append(facts, item)
		}
	}
	if len(topics) > 1 {
		return nil, true
	}
	if len(stages) > 0 && progressQuestion.MatchString(text) {
		var progress []contracts.PersonValue
		for _, stage := range stages {
			parts := strings.Split(stage.Category, "：")
			if progressQuestion.MatchString(parts[2]) {
				progress = append(progress, stage)
			}
		}
		if len(progress) > 0 {
			stages = progress
		}
		facts = nil
	}
	values := append(stages, facts...)
	return values, false
}
