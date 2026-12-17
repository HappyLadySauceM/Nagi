package infrastructure

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
)

// Rank only live sources. Index descriptions never become model evidence.
// 仅对当前有效来源排序，索引描述不进入模型证据。
type signal struct {
	id, root, speaker int64
	same              bool
	literal, concept  int
}
type candidate struct {
	root, latest int64
	rows         []signal
	ranks        map[string]int
	score        float64
}

func fuse(rows []signal, q contracts.TopicQuery, subject int64, a *contracts.TopicAudit) []*candidate {
	groups := map[int64]*candidate{}
	for _, r := range rows {
		c := groups[r.root]
		if c == nil {
			c = &candidate{root: r.root, ranks: map[string]int{}}
			groups[r.root] = c
		}
		c.latest = max(c.latest, r.id)
		c.rows = append(c.rows, r)
		if r.id == q.Quote {
			c.ranks["quote"] = 1
		}
		if r.speaker == cmp.Or(subject, q.UserID) {
			c.ranks["person"] = 1
		}
		if r.same {
			c.ranks["session"] = 1
		}
		if r.same && r.speaker == q.Prior && q.Prior != 0 {
			c.ranks["continuation"] = 1
		}
		if r.speaker != c.rows[0].speaker {
			c.ranks["relation"] = 1
		}
		c.ranks["literal"] = max(c.ranks["literal"], r.literal)
		c.ranks["concept"] = max(c.ranks["concept"], r.concept)
	}
	a.Routes = map[string]int{}
	var all []*candidate
	for _, c := range groups {
		if subject != 0 && c.ranks["person"] == 0 {
			a.Excluded++
			continue
		}
		all = append(all, c)
	}
	// Reciprocal rank fusion, with an explicit priority for direct references.
	// 通过倒数排名融合各路结果，用户明确引用优先。
	for _, route := range []string{"person", "session", "relation", "literal", "concept", "continuation", "quote"} {
		var list []*candidate
		for _, c := range all {
			if c.ranks[route] > 0 {
				list = append(list, c)
			}
		}
		slices.SortFunc(list, func(x, y *candidate) int {
			return cmp.Or(cmp.Compare(y.ranks[route], x.ranks[route]), cmp.Compare(y.latest, x.latest))
		})
		weight := 1.0
		switch route {
		case "quote":
			weight = 100
		case "literal", "concept":
			weight = 5
		case "continuation":
			weight = 2
		}
		a.Routes[route] = len(list)
		for i, c := range list {
			c.score += weight / float64(60+i)
		}
	}
	slices.SortFunc(all, func(x, y *candidate) int {
		return cmp.Or(cmp.Compare(y.score, x.score), cmp.Compare(y.latest, x.latest))
	})
	return all
}

func (s *TopicSelector) ranked(ctx context.Context, q contracts.TopicQuery, subject int64, text string, budget int, a *contracts.TopicAudit, history bool) ([]snippet, error) {
	if a.Timings == nil {
		a.Timings = make(map[string]int64)
	}
	start := time.Now()
	defer func() { a.Timings["retrieve"] = time.Since(start).Milliseconds() - a.Timings["sort"] }()
	rows, err := s.Repo.pool.Query(ctx, indexSources+`
 SELECT e.id,e.root,e.sender_id,e.conversation_id=$3,
 CASE WHEN d.terms ?| $4 THEN (SELECT count(*) FROM unnest($4::text[]) w WHERE d.terms ? w) ELSE 0 END,
 CASE WHEN d.concepts ?| $4 THEN (SELECT count(*) FROM unnest($4::text[]) w WHERE d.concepts ? w) ELSE 0 END
 FROM eligible e LEFT JOIN recall_documents d ON d.bot_id=e.bot_id AND d.message_id=e.id AND d.revision=e.revision AND (d.terms ?| $4 OR d.concepts ?| $4)
 WHERE e.bot_id=$1 AND e.id<$2 AND e.root<$2 AND (e.learned OR $5 OR e.id=$6)
 ORDER BY e.id DESC`, q.BotID, q.TriggerID, q.ConversationID, terms(text), history, q.Quote)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var signals []signal
	for rows.Next() {
		var r signal
		if err = rows.Scan(&r.id, &r.root, &r.speaker, &r.same, &r.literal, &r.concept); err != nil {
			return nil, err
		}
		signals = append(signals, r)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	sorting := time.Now()
	groups := fuse(signals, q, subject, a)
	// Fetch a page of anchors first, then other speakers in round-robin order.
	// 先为各话题保留锚点，再轮流补齐相关发言。
	var ids []int64
	page := max(1, budget/8)
	for _, c := range groups {
		slices.SortStableFunc(c.rows, func(x, y signal) int {
			rank := func(r signal) int {
				n := r.literal + r.concept
				if r.speaker == subject {
					n += 10000
				}
				if r.id == q.Quote {
					n += 20000
				}
				return n
			}
			return cmp.Compare(rank(y), rank(x))
		})
	}
	for i := 0; len(ids) < page; i++ {
		before := len(ids)
		for _, c := range groups {
			if i < len(c.rows) {
				ids = append(ids, c.rows[i].id)
			}
			if len(ids) >= page {
				break
			}
		}
		if len(ids) == before {
			break
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	a.Timings["sort"] = time.Since(sorting).Milliseconds()
	evidence, err := snippets(ctx, s.Repo.pool.QueryRow, q.ProfileRequest, ids)
	if err != nil {
		return nil, err
	}
	byID := map[int64]snippet{}
	for _, r := range evidence {
		byID[r.ID] = r
	}
	var out []snippet
	for _, id := range ids {
		if r, ok := byID[id]; ok {
			out = append(out, r)
		}
	}
	a.Filtered = len(ids) - len(out)
	a.Pool = len(groups)
	return out, nil
}

// Link explicit subject labels only. A question about a later stage is not a progress report.
// 只关联同一成员已确认的实体标签，询问未来阶段不能证明已达到该进度。
func entity(label string) string {
	parts := strings.Split(label, "：")
	if len(parts) < 3 {
		return ""
	}
	name := strings.ToLower(parts[1])
	prefix := strings.TrimLeftFunc(name, func(r rune) bool { return r >= 'a' && r <= 'z' || r >= '0' && r <= '9' })
	if len(name)-len(prefix) >= 3 && (prefix == "" || unicode.Is(unicode.Han, []rune(prefix)[0])) {
		name = strings.TrimSuffix(name, prefix)
	}
	return parts[0] + "：" + name
}

func linkedEvidence(selected, offered []snippet, subject int64) []snippet {
	keys := map[string]bool{}
	used := map[int64]bool{}
	for _, r := range selected {
		if subject != 0 && r.Speaker == subject && entity(r.Label) != "" {
			keys[entity(r.Label)] = true
		}
		used[r.ID] = true
	}
	for _, r := range offered {
		if !used[r.ID] && r.Speaker == subject && keys[entity(r.Label)] {
			selected = append(selected, r)
		}
	}
	selected = slices.DeleteFunc(selected, func(r snippet) bool {
		text := strings.TrimSpace(r.Text)
		return strings.HasSuffix(r.Label, "：问题") || strings.HasSuffix(text, "？") || strings.HasSuffix(text, "?")
	})
	slices.SortFunc(selected, func(x, y snippet) int { return cmp.Compare(y.ID, x.ID) })
	return selected
}
