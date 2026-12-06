package domain

import "testing"

func TestVerifiedProfileKeepsConsentAndSubjectBoundToEvidence(t *testing.T) {
	cases := []struct {
		name, source              string
		proposal                  ProfileProposal
		valid, portable, explicit bool
	}{
		{"explicit address", "请记住我叫茶盏", ProfileProposal{"address", "茶盏", "我叫茶盏", "learn", "personal"}, true, true, true},
		{"style", "我希望你的回复简洁一点", ProfileProposal{"reply_style", "简洁一点", "我希望你的回复简洁一点", "learn", "personal"}, true, true, false},
		{"local wording", "只在本群请叫我茶盏", ProfileProposal{"address", "茶盏", "只在本群请叫我茶盏", "learn", "personal"}, true, false, false},
		{"model limits scope", "我叫茶盏", ProfileProposal{"address", "茶盏", "我叫茶盏", "learn", "source"}, true, false, false},
		{"restriction in next clause", "我叫茶盏，只说一次", ProfileProposal{"address", "茶盏", "我叫茶盏", "learn", "personal"}, true, false, false},
		{"compound address", "叫我小林，回答尽量简短", ProfileProposal{"address", "小林", "叫我小林", "learn", "personal"}, true, true, false},
		{"compound style", "叫我小林，回答尽量简短", ProfileProposal{"reply_style", "简短", "回答尽量简短", "learn", "personal"}, true, true, false},
		{"compound local", "叫我小林，回答尽量简短，只在本群使用", ProfileProposal{"reply_style", "简短", "回答尽量简短", "learn", "personal"}, true, false, false},
		{"unclear restriction", "叫我小林，回答尽量简短，只和你说", ProfileProposal{"address", "小林", "叫我小林", "learn", "personal"}, false, false, false},
		{"temporary style", "我希望这次回答简短", ProfileProposal{"reply_style", "简短", "我希望这次回答简短", "learn", "personal"}, false, false, false},
		{"question", "三角洲怎么玩？", ProfileProposal{"interest", "三角洲", "三角洲怎么玩？", "learn", "personal"}, false, false, false},
		{"hearsay", "他说我喜欢收藏地图", ProfileProposal{"interest", "收藏地图", "我喜欢收藏地图", "learn", "personal"}, false, false, false},
		{"fabricated quote", "我喜欢收藏地图", ProfileProposal{"interest", "收藏门票", "我喜欢收藏门票", "learn", "personal"}, false, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, valid := VerifiedProfile(c.source, c.proposal)
			if valid != c.valid || got.Portable != c.portable || got.Explicit != c.explicit {
				t.Fatalf("verified profile = %+v, valid=%v", got, valid)
			}
		})
	}
}
