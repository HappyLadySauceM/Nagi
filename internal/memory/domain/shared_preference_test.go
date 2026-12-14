package domain

import "testing"

func TestVerifiedPreferenceStatement(t *testing.T) {
	tests := []struct {
		category, value, evidence, source string
		want                              bool
	}{
		{"game", "星露谷物语", "星露谷物语是我最爱玩的游戏", "说到种田游戏，星露谷物语是我最爱玩的游戏。", true},
		{"game", "Stardew Valley", "stardew valley is my favourite game", "For me, stardew valley is my favourite game.", true},
		{"hobby", "摄影", "我喜欢摄影", "朋友说我喜欢摄影", false},
		{"game", "原神", "我喜欢原神", "我喜欢原神吗？", false},
		{"game", "原神", "我喜欢原神", "我喜欢原神只是今天心血来潮", false},
		{"game", "原神", "我喜欢原神", "我喜欢玩星露谷物语", false},
		{"game", "stardew", "I like mystardew", "I like mystardew", false},
		{"food", "烤鸡、汉堡", "我最喜欢吃烤鸡、汉堡", "我最喜欢吃烤鸡、汉堡", false},
		{"hobby", "密码A19", "我喜欢密码A19", "我喜欢密码A19", false},
		{"medical", "药品", "我喜欢药品", "我喜欢药品", false},
	}
	for _, tc := range tests {
		t.Run(tc.source, func(t *testing.T) {
			if got := VerifiedPreferenceStatement(tc.category, tc.value, tc.evidence, tc.source); got != tc.want {
				t.Fatalf("allowed = %v, want %v", got, tc.want)
			}
		})
	}
}
