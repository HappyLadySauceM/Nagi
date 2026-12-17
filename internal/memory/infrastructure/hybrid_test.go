package infrastructure

import (
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
)

func TestFusionScale(t *testing.T) {
	for _, size := range []int{100, 1000, 10000} {
		rows := make([]signal, size)
		for i := range rows {
			id := int64(i + 1)
			rows[i] = signal{id: id, root: id, speaker: 1 + id%37, same: i%3 == 0, literal: i % 2, concept: i % 3}
		}
		hits := 0
		for n := 0; n < 200; n++ {
			i := (n*7919 + 13) % size
			original := rows[i]
			q := contracts.TopicQuery{ProfileRequest: contracts.ProfileRequest{UserID: 99}}
			subject := int64(0)
			switch n % 4 {
			case 0:
				q.Quote = original.id
			case 1:
				q.Prior = original.speaker
				subject = q.Prior
				rows[i].same = true
				rows[i].literal = 4
			case 2:
				rows[i].literal = 5
			case 3:
				rows[i].concept = 6
			}
			groups := fuse(rows, q, subject, &contracts.TopicAudit{})
			rows[i] = original
			found := false
			left := 2048
			for _, c := range groups {
				left -= 32 + int(c.root%24)
				if left < 0 {
					break
				}
				if c.root == original.root {
					found = true
					hits++
					break
				}
			}
			if !found && n%4 < 2 {
				t.Fatalf("lost anchor %d/%d", n, size)
			}
		}
		t.Logf("%d topics: %d/200", size, hits)
		if hits < 190 {
			t.Fatal("recall below 95%")
		}
	}
}
func TestSelectSharedExperience(t *testing.T) {
	rows := []snippet{{ID: 1, Root: 1, Speaker: 4}, {ID: 2, Root: 1, Speaker: 5}, {ID: 3, Root: 3, Speaker: 4}, {ID: 4, Root: 4, Speaker: 4}}
	matched, cat := selectSnippets(`{"ids":[1,3,4],"category":"other"}`, rows, 4)
	if len(matched) != 4 || cat != "other" {
		t.Fatal(matched, cat)
	}
}

func TestLinkedEvidenceSeparatesQuestionsAndSpeakers(t *testing.T) {
	offered := []snippet{
		{ID: 9, Root: 9, Speaker: 2, Label: "游戏：GTNH发电：问题", Text: "到了EV怎么供电"},
		{ID: 10, Root: 9, Speaker: 2, Label: "游戏：GTNH发电：尝试", Text: "小发电机"},
		{ID: 8, Root: 8, Speaker: 2, Label: "游戏：GTNH：阶段", Text: "在LV时期"},
		{ID: 7, Root: 7, Speaker: 3, Label: "游戏：GTNH：阶段"},
		{ID: 6, Root: 6, Speaker: 2, Label: "现实：GTNH：阶段"},
		{ID: 5, Root: 5, Speaker: 2, Label: "游戏：GTNH2：阶段"},
	}
	got := linkedEvidence(offered[:2:2], offered, 2)
	if len(got) != 2 || got[0].ID != 10 || got[1].ID != 8 {
		t.Fatal(got)
	}
}
