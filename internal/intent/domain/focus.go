package domain

import (
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

// FocusTurn is the confirmed outbound turn selected for this sender and topic.
// FocusTurn 是已确认发给当前发送者、关联当前话题的一轮回复。
type FocusTurn struct {
	Text      string
	SentAt    time.Time
	MessageID int64
}

const (
	ReasonFocusConfirmation = "focus_confirmation_answer"
	ReasonFocusChoice       = "focus_choice_answer"
	ReasonFocusMaterial     = "focus_requested_material"
	ReasonFocusQuestion     = "focus_invited_question"
	ReasonFocusFollowup     = "focus_followup"
	ReasonFocusClosed       = "focus_closed"
	ReasonFocusOther        = "focus_other_recipient"
)

func (in Input) focusWithin(limit time.Duration) bool {
	if in.Task.Kind != "group" || in.Focus == nil || in.Focus.SentAt.IsZero() {
		return false
	}
	sent, arrived := in.Focus.SentAt, in.Task.Message.CreatedAt
	return !arrived.Before(sent) && !in.Now.Before(arrived) && in.Now.Sub(sent) <= limit
}

var (
	negatedMaterial   = regexp.MustCompile(`(不要|不用|不必|无需|不需要|不建议|禁止|别)(再|给我)?(发|传|上传|提供|贴|给)`)
	otherAddressee    = regexp.MustCompile(`^(大家|各位|群友们?|你们|有人)([，,：:\s]|有|谁|能|看|听|知道|觉得|认识|玩)|^(小|老|阿)[\p{Han}]{1,3}[，,：:\s]*你`)
	quotedQuestion    = regexp.MustCompile(`^[“「『"].*[?？].*[”」』"]$|(?:说|问)[：:，,]?\s*[“「『"].*[?？].*[”」』"]$`)
	clarificationSlot = regexp.MustCompile(`(哪个|哪部|哪款|哪种|哪一[个部款种]|什么)(作品|游戏|版本|型号|平台|系列|角色|软件|系统)`)
	slotAnswer        = regexp.MustCompile(`^[\p{L}\p{N}·《》-]{1,16}(里面的|里边的|里的|版本|版|型号|系列)$`)
	confirmation      = regexp.MustCompile(`(要不要|需不需要|是否需要|可以吗|行吗|好吗|好不好|需要我.{1,15}[吗嘛？?])`)
	confirmAnswer     = regexp.MustCompile(`^(好[的呀啊]?|嗯+|可以|要|需要|行|是的)[。.!！~～]*$`)
	focusEnd          = regexp.MustCompile(`^(好[的吧]?|嗯+|收到了?|明白了?|了解了?|谢谢(你|啦|了)?|多谢|感谢|辛苦了|拜拜|再见|不用了|不聊了|没事了|就这样|先这样|不需要了)([呀啊啦哈哦呢~～，,。.!！\s]|谢谢|再见|拜拜)*$`)
	invitation        = regexp.MustCompile(`(想|要)(问|查|搜|了解|知道|聊)(些|点)?什么|有什么(其他|别的|想问的)?问题|有(什么)?问题.{0,8}(问我|发我|告诉我)|随时(提问|问我)|可以(直接|继续)?(问我|提问)|尽管问|把.{0,6}问题.{0,4}(发|告诉)我`)
	materialRequest   = regexp.MustCompile(`(发.{1,12}给我|发给我|发我|上传|提供|贴出|发[个一下来份张]|给我看|传给我|传上来|能发|请发)`)
)

func focusBlock(in Input, cls Classification) string {
	if in.Task.Kind != "group" {
		return ""
	}
	active := in.focusWithin(5 * time.Minute)
	for _, seg := range in.Task.Segments {
		other := seg.Type == ob.SegAt && seg.Data["qq"] != "all" && seg.Data["qq"] != itoa(in.Task.BotID) && !(cls.Available && cls.PrimaryScene == "J02" && cls.Target == TargetSelfAgent && in.MentionsBot())
		if seg.Type == ob.SegReply && !(active && in.Focus.MessageID != 0 && seg.Data["id"] == itoa(in.Focus.MessageID)) {
			other = active && !in.RepliesToBot()
			for _, msg := range in.Recent {
				if !msg.IsBot && msg.MessageID != 0 && itoa(msg.MessageID) == seg.Data["id"] {
					other = true
					break
				}
			}
		}
		if other {
			if !active && cls.Class() == SceneClassD {
				return ReasonNoResponseNeeded
			}
			return ReasonFocusOther
		}
	}
	if !active {
		return ""
	}
	text := strings.TrimSpace(in.Task.Message.Text)
	if strings.HasPrefix(text, "@") || strings.HasPrefix(text, "＠") {
		if !addressesBotWithText(in) && !in.MentionsBot() {
			return ReasonFocusOther
		}
	}
	if otherAddressee.MatchString(text) || quotedQuestion.MatchString(text) {
		return ReasonFocusOther
	}
	if focusEnd.MatchString(text) && !(confirmation.MatchString(in.Focus.Text) && confirmAnswer.MatchString(text)) {
		return ReasonFocusClosed
	}
	return ""
}

func focusAsks(text string) bool {
	return strings.ContainsAny(text, "?？") || strings.HasSuffix(text, "吗") || strings.HasSuffix(text, "嘛") || strings.HasSuffix(text, "么") || strings.HasSuffix(text, "呢")
}

func focusChoice(prompt, text string) bool {
	if !strings.Contains(prompt, "还是") && !strings.Contains(prompt, "或者") {
		return false
	}
	text = strings.TrimFunc(text, func(r rune) bool { return unicode.IsPunct(r) || unicode.IsSpace(r) })
	if utf8.RuneCountInString(text) > 24 {
		return false
	}
	for _, prefix := range []string{"我说的是", "我指的是", "我选", "是"} {
		if rest, ok := strings.CutPrefix(text, prefix); ok {
			text = rest
			break
		}
	}
	for _, suffix := range []string{"里面的", "里边的", "那个", "里的", "的"} {
		if rest, ok := strings.CutSuffix(text, suffix); ok {
			text = rest
			break
		}
	}
	if text == "前者" || text == "后者" || text == "第一个" || text == "第二个" {
		return true
	}
	if utf8.RuneCountInString(text) < 2 {
		return false
	}
	for _, sentence := range strings.FieldsFunc(prompt, func(r rune) bool { return strings.ContainsRune("。！？!?；;\n", r) }) {
		if (strings.Contains(sentence, "还是") || strings.Contains(sentence, "或者")) && strings.Contains(strings.ToLower(sentence), strings.ToLower(text)) {
			return true
		}
	}
	return false
}

func requestedMaterial(in Input, prompt string) bool {
	for _, clause := range strings.FieldsFunc(prompt, func(r rune) bool { return strings.ContainsRune("，,。！？!?；;\n", r) }) {
		if materialRequest.MatchString(clause) && !negatedMaterial.MatchString(clause) && matchesMaterial(in, clause) {
			return true
		}
	}
	return false
}

func matchesMaterial(in Input, prompt string) bool {
	for _, seg := range in.Task.Segments {
		switch seg.Type {
		case ob.SegImage:
			if strings.Contains(prompt, "图") || strings.Contains(prompt, "照片") {
				return true
			}
		case "file":
			if strings.Contains(prompt, "文件") || strings.Contains(prompt, "文档") {
				return true
			}
		case ob.SegVideo:
			if strings.Contains(prompt, "视频") {
				return true
			}
		case ob.SegRecord:
			if strings.Contains(prompt, "语音") || strings.Contains(prompt, "录音") {
				return true
			}
		}
	}
	if strings.Contains(prompt, "链接") || strings.Contains(prompt, "网址") {
		u, err := url.Parse(strings.TrimSpace(in.Task.Message.Text))
		return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != ""
	}
	return false
}

// FocusContinuation returns the evidence for an implicit reply, or an empty string.
// FocusContinuation 返回支持隐式接续的证据原因码，证据不足时返回空串。
func FocusContinuation(in Input, cls Classification) string {
	if !in.focusWithin(5*time.Minute) || focusBlock(in, cls) != "" {
		return ""
	}
	return focusEvidence(in, cls)
}

func focusEvidence(in Input, cls Classification) string {
	prompt, text := in.Focus.Text, strings.TrimSpace(in.Task.Message.Text)
	switch {
	case confirmation.MatchString(prompt) && confirmAnswer.MatchString(text):
		return ReasonFocusConfirmation
	case focusChoice(prompt, text) || clarificationSlot.MatchString(prompt) && slotAnswer.MatchString(strings.TrimRight(text, "。！!")):
		return ReasonFocusChoice
	case requestedMaterial(in, prompt):
		return ReasonFocusMaterial
	case invitation.MatchString(prompt) && focusAsks(text):
		return ReasonFocusQuestion
	}
	if cls.Available && (cls.Class() == SceneClassD || cls.Target == TargetHuman || cls.Target == TargetOtherAgent || cls.PrimaryScene == "H04") {
		return ""
	}
	if in.focusWithin(90*time.Second) && (cls.Available && cls.Class() == SceneClassB && cls.Target == TargetSelfAgent || focusAsks(text) && (strings.HasPrefix(text, "那") || strings.HasPrefix(text, "所以") || strings.HasPrefix(text, "刚才"))) {
		return ReasonFocusFollowup
	}
	return ""
}
