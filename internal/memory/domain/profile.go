package domain

import (
	"regexp"
	"slices"
	"strings"
)

type ProfileProposal struct {
	Predicate string `json:"predicate"`
	Value     string `json:"value"`
	Evidence  string `json:"evidence"`
	Operation string `json:"operation"`
	Scope     string `json:"scope"`
}

type ProfileObservation struct {
	Predicate string
	Value     string
	Explicit  bool
	Portable  bool
	Forget    bool
}

var profileRemember = regexp.MustCompile(`(?i)^(?:(?:请你?|麻烦你)?(?:帮我)?记(?:住|下)|remember(?: that)?)\s*[:：]?\s*`)
var profileForget = regexp.MustCompile(`(?i)^(?:请你?)?(?:忘掉|忘记|不要(?:再)?记住|不用(?:再)?记住|忘了|forget)\s*[:：]?\s*`)
var profileLocal = regexp.MustCompile(`(?i)(?:本群|这个群|群里|这里|在这|只在|仅在|只告诉|只跟|仅限|私聊|保密|不外传|不许|别(?:说|告诉|外传|让)|不要(?:外传|告诉|说出去|让)|不公开|this group|this chat|private|confidential|between us|do not share|don.t share|only here)`)
var profileSensitive = regexp.MustCompile(`(?i)(?:密码|验证码|令牌|身份证|手机号|住址|银行卡|诊断|病史|password|token|verif(?:ication|y) code|social security|address|phone number)`)
var profileAddress = regexp.MustCompile(`(?i)^(?:我叫|我的(?:名字|昵称)是|(?:我希望(?:你|大家)?|请你?|以后你?|你可以)叫我|我希望被称为|以后(?:请)?称呼我为|(?:please )?call me\s+|my (?:name|nickname) is\s+)(.+)$`)
var profileInterest = regexp.MustCompile(`(?i)^(?:我(?:一直|一向|平时|长期|比较|很|最)?(?:喜欢|热爱|偏爱)|我对\s*|我的(?:爱好|兴趣)是|I (?:really |always )?(?:like|love|prefer)\s+|my (?:hobby|interest) is\s+)(.+)$`)
var profileInterestChange = regexp.MustCompile(`^(?:我(?:现在|已经)?不(?:再)?喜欢)(.+?)(?:了)?$`)
var profileScopedAddress = regexp.MustCompile(`^(?:(?:只|仅)?在(?:本群|这个群|群里)|(?:只|仅)?在私聊(?:里)?)`)
var profileCorrection = regexp.MustCompile(`^(?:别再叫我[^，,。；;]{1,24}[，,；;]\s*|(?:更正一下|我改主意了)[：:，,]\s*)`)
var profileStyle = regexp.MustCompile(`(?i)(?:回复|回答|解释|答复|说话|answer|reply|response)`)

const profileStyleValues = `(?:简短(?:一点|一些|些)?|简洁(?:一点|一些|些)?|详细(?:一点|一些|些)?|直接(?:一点|一些|些)?|先给结论|先说结论|少用表情|不要用表情|用中文|用英文|短一点|多举例|分点说明|口语一点|正式一点|brief|concise|detailed|direct|in Chinese|in English|with examples)`

var profileStyleValue = regexp.MustCompile(`(?i)^` + profileStyleValues + `$`)
var profileStyleClauseValue = regexp.MustCompile(`(?i)` + profileStyleValues)
var profileStylePreference = regexp.MustCompile(`(?i)^(?:我(?:想要|希望|喜欢|偏好)|以后|平时|请|每次|回答我|给我|I (?:want|prefer|like)|please|(?:your )?(?:answers?|replies))`)

// VerifiedProfile keeps the model proposal tied to one complete first-person source clause.
// VerifiedProfile 将模型提议绑定到一个完整的本人原文分句。
func VerifiedProfile(source string, proposal ProfileProposal) (ProfileObservation, bool) {
	var observation ProfileObservation
	source = strings.TrimSpace(source)
	evidence := strings.TrimSpace(proposal.Evidence)
	value := normalizeFactValue(proposal.Value)
	if value == "" || evidence == "" || profileSensitive.MatchString(source) || strings.ContainsAny(source, "?？\n\r") {
		return observation, false
	}
	remaining := profileRemember.ReplaceAllString(source, "")
	explicit := source != remaining
	remaining = profileCorrection.ReplaceAllString(remaining, "")
	forget := profileForget.MatchString(remaining)
	remaining = profileForget.ReplaceAllString(remaining, "")
	validatedText := remaining
	if proposal.Predicate == "interest" && proposal.Operation == "forget" {
		correction := profileInterestChange.FindStringSubmatch(remaining)
		if len(correction) == 2 {
			forget = true
			validatedText = "我喜欢" + correction[1]
			if evidence == remaining {
				evidence = validatedText
			}
		}
	}
	if !slices.Contains(directFactClauses(validatedText), evidence) {
		return observation, false
	}
	switch proposal.Predicate {
	case "address":
		match := profileAddress.FindStringSubmatch(profileScopedAddress.ReplaceAllString(evidence, ""))
		if len(match) == 0 && strings.HasPrefix(evidence, "叫我") {
			match = profileAddress.FindStringSubmatch("请" + evidence)
		}
		if len(match) != 2 || value != normalizeFactValue(match[1]) {
			return observation, false
		}
	case "interest":
		match := profileInterest.FindStringSubmatch(evidence)
		if len(match) != 2 || value != normalizeFactValue(strings.TrimSuffix(match[1], "感兴趣")) {
			return observation, false
		}
	case "reply_style":
		if !profileStyle.MatchString(evidence) || !profileStylePreference.MatchString(evidence) ||
			!profileStyleValue.MatchString(value) || !strings.Contains(evidence, value) {
			return observation, false
		}
	default:
		return observation, false
	}
	if forget != (proposal.Operation == "forget") || !forget && proposal.Operation != "learn" {
		return observation, false
	}
	return ProfileObservation{
		Predicate: proposal.Predicate, Value: value, Explicit: explicit,
		Portable: proposal.Scope == "personal" && len(directFactClauses(validatedText)) == 1 && !profileLocal.MatchString(source), Forget: forget,
	}, true
}

// LegacyProfileIdentity recognizes the current profile vocabulary in an older exact memory clause.
// LegacyProfileIdentity 从旧版逐字记忆分句中识别符合当前档案词汇的事实。
func LegacyProfileIdentity(content string) (ProfileObservation, bool) {
	content = strings.TrimPrefix(strings.TrimSpace(content), "本人自述：")
	if fact, ok := FactFromContent(content); ok {
		switch fact.Predicate {
		case "self_name", "preferred_address":
			return ProfileObservation{Predicate: "address", Value: fact.Value, Portable: true}, true
		case "preference_like", "favorite_tea":
			return ProfileObservation{Predicate: "interest", Value: fact.Value, Portable: true}, true
		}
	}
	clauses := directFactClauses(content)
	if len(clauses) != 1 {
		return ProfileObservation{}, false
	}
	clause := clauses[0]
	proposal := ProfileProposal{Evidence: clause, Operation: "learn", Scope: "personal"}
	switch {
	case profileAddress.MatchString(profileScopedAddress.ReplaceAllString(clause, "")):
		proposal.Predicate = "address"
		proposal.Value = profileAddress.FindStringSubmatch(profileScopedAddress.ReplaceAllString(clause, ""))[1]
	case profileInterest.MatchString(clause):
		proposal.Predicate = "interest"
		proposal.Value = strings.TrimSuffix(profileInterest.FindStringSubmatch(clause)[1], "感兴趣")
	case profileStyle.MatchString(clause):
		proposal.Predicate = "reply_style"
		proposal.Value = profileStyleClauseValue.FindString(clause)
	}
	return VerifiedProfile(content, proposal)
}
