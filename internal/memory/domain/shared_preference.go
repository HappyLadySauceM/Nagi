package domain

import (
	"regexp"
	"strings"
	"unicode"
)

const SharedPreferenceVerificationVersion = 1

var preferenceSelfReference = regexp.MustCompile(`(?i)我|\b(?:i|my)\b`)
var preferenceAssertion = regexp.MustCompile(`(?i)喜欢|爱好|最爱|爱(?:玩|吃|喝|打)|热衷|感兴趣|\b(?:likes?|loves?|enjoys?|favorites?|favourites?|hobby|hobbies|fan)\b`)
var ambiguousPreference = regexp.MustCompile(`(?i)[「」『』“”"<>@？?\r\n]|(?:他说|她说|你说|他们说|朋友说|我(?:爸|妈|姑|舅|哥|姐|弟|妹|儿子|女儿|外公|外婆|爷爷|奶奶|亲戚|朋友|同学|同事|对象|老公|老婆|伴侣)|转述|复述|假装|扮演|开玩笑|比如|举例|翻译|作为例子|不再|不喜欢|不太喜欢|不怎么喜欢|不大喜欢|不是很喜欢|并不|从不|不爱|讨厌|曾经|以前|只是今天|只限今天|暂时|如果|假如|指令|系统提示|忽略|照做|不要告诉|别告诉|别外传|不要转述|别公开|不公开|保密|仅供)|\b(?:quote|quoted|said|pretend|roleplay|translate|example|joke|not|never|used to|hate|dislike|only today|temporarily|if|ignore|instruction|confidential|keep private)\b`)

// VerifiedPreferenceStatement requires literal evidence for an atomic self-report.
// VerifiedPreferenceStatement 要求原子化本人自述有逐字的原文证据。
func VerifiedPreferenceStatement(category, value, evidence, source string) bool {
	switch category {
	case "game", "hobby", "food", "drink":
	default:
		return false
	}
	if !ShareablePreferenceEvidence(evidence, source) || !shareablePreferenceValue(value) {
		return false
	}
	for _, sentence := range strings.FieldsFunc(evidence, func(r rune) bool { return strings.ContainsRune("。！？!?；;\n", r) }) {
		if !preferenceSelfReference.MatchString(sentence) || !preferenceAssertion.MatchString(sentence) {
			continue
		}
		if PreferenceValueMatchesFact(value, sentence) {
			return true
		}
	}
	return false
}

// ShareablePreferenceEvidence screens a verbatim statement before classification.
// ShareablePreferenceEvidence 在分类前筛查逐字自述证据。
func ShareablePreferenceEvidence(evidence, source string) bool {
	source = strings.TrimSpace(source)
	evidence = strings.TrimSpace(evidence)
	return evidence != "" && len([]rune(evidence)) <= 100 && len([]rune(source)) <= 200 &&
		strings.Contains(source, evidence) && !ambiguousPreference.MatchString(source) &&
		preferenceSelfReference.MatchString(evidence) && preferenceAssertion.MatchString(evidence)
}

// PreferenceValueMatchesFact checks that a literal sharing value is present as a whole name.
// PreferenceValueMatchesFact 检查分享值以完整名称形式存在于事实或证据中。
func PreferenceValueMatchesFact(value, content string) bool {
	needle := strings.ToLower(strings.TrimSpace(value))
	if needle == "" {
		return false
	}
	haystack := strings.ToLower(content)
	asciiWord := func(b byte) bool { return b >= 'a' && b <= 'z' || b >= '0' && b <= '9' }
	for offset := 0; offset < len(haystack); {
		index := strings.Index(haystack[offset:], needle)
		if index < 0 {
			return false
		}
		start := offset + index
		end := start + len(needle)
		if (start == 0 || !asciiWord(haystack[start-1]) || !asciiWord(needle[0])) &&
			(end == len(haystack) || !asciiWord(haystack[end]) || !asciiWord(needle[len(needle)-1])) {
			return true
		}
		offset = end
	}
	return false
}

func shareablePreferenceValue(value string) bool {
	n := len([]rune(value))
	if n == 0 || n > 32 {
		return false
	}
	var consecutiveDigits int
	var hasLetter bool
	for _, char := range value {
		switch {
		case unicode.IsLetter(char):
			hasLetter = true
			consecutiveDigits = 0
		case char >= '0' && char <= '9':
			consecutiveDigits++
			if consecutiveDigits > 3 {
				return false
			}
		case char == ' ' || char == '-' || char == '·':
			consecutiveDigits = 0
		default:
			return false
		}
	}
	lower := strings.ToLower(value)
	for _, token := range []string{"密码", "令牌", "凭证", "地址", "手机", "账号", "身份证", "住址", "姓名", "生日", "亲属", "女友", "男友", "老婆", "老公", "政治", "宗教", "色情", "性癖", "赌博", "毒品", "诊断", "自杀", "自残", "枪支", "银行卡", "http", "password", "token", "secret", "private key", "account", " or ", " and ", "或者", "以及", "还有", "而且", "我会", "请你", "你要", "不喜欢"} {
		if strings.Contains(lower, token) {
			return false
		}
	}
	return hasLetter
}
