package domain

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	imageSlot = regexp.MustCompile("截图|图片|照片|相片|图像|截屏|(?i:screenshot|photo|image)")
	resumeCue = regexp.MustCompile("继续(?:讨论)?|刚才|之前|上次|接着|改成|改为|重新|(?i:\\b(?:resume|continue|previous)\\b)")
)

// ResumeMatch requires a concrete link to the delivered turn. The caller checks
// uniqueness across turns and validates explicit platform quotes separately.
// ResumeMatch 核对本轮与已送达回合的具体联系。调用方负责跨任务消歧及平台引用校验。
func ResumeMatch(text, source, reply string, slots []string, awaiting, image bool) string {
	text = strings.ReplaceAll(text, "[图片]", " ")
	if awaiting {
		for _, slot := range slots {
			slot = strings.TrimSpace(slot)
			if slot == "" || !strings.Contains(reply, slot) {
				continue
			}
			if imageSlot.MatchString(slot) {
				if image {
					return "requested_image"
				}
				continue
			}
			field := strings.ReplaceAll(slot, "的", "")
			if len([]rune(field)) >= 2 && strings.Contains(strings.ReplaceAll(text, "的", ""), field) {
				return "requested_field"
			}
		}
	}
	if !resumeCue.MatchString(text) {
		return ""
	}
	// Compare literal phrases, excluding attachment placeholders and the cue itself.
	// 仅比较完整的原文短语，排除附件占位符和恢复提示本身。
	clean := func(s string) string { return resumeCue.ReplaceAllString(strings.ReplaceAll(s, "[图片]", " "), " ") }
	prior := clean(source) + " " + clean(reply)
	for _, word := range strings.FieldsFunc(clean(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len([]rune(word)) >= 4 && strings.Contains(prior, word) {
			return "explicit_topic"
		}
	}
	return ""
}
