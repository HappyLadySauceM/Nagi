package application

import (
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Drafts holds short-lived assistant text only. It never blocks generation on a client.
// Drafts 仅暂存生成中的回复正文，客户端读取速度不会阻塞模型。
type Drafts struct {
	mu   sync.Mutex
	jobs map[int64]*draft
}

type draft struct {
	bot          int64
	conversation string
	until        time.Time
	frame        Draft
}

type Draft struct {
	ID     string `json:"id"`
	Job    int64  `json:"job,string"`
	Source int64  `json:"source,string"`
	Text   string `json:"text"`
}

func (d *Drafts) begin(bot int64, conversation string, job, source int64) (func(string), func()) {
	if d == nil || bot <= 0 || conversation == "" || job <= 0 || source <= 0 {
		return nil, func() {}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.jobs == nil {
		d.jobs = make(map[int64]*draft)
	}
	now := time.Now()
	for key, v := range d.jobs {
		if now.After(v.until) {
			delete(d.jobs, key)
		}
	}
	if len(d.jobs) >= 64 && d.jobs[job] == nil {
		return nil, func() {}
	}
	v := &draft{bot: bot, conversation: conversation, until: now.Add(3 * time.Minute), frame: Draft{ID: uuid.NewString(), Job: job, Source: source}}
	d.jobs[job] = v
	closeDraft := func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.jobs[job] == v {
			delete(d.jobs, job)
		}
	}
	// Hold back even the partial control prefix across chunk boundaries.
	// 即使控制标记跨越多个分块，也不能把部分标记发给浏览器。
	var pending string
	var finished bool
	appendText := func(chunk string) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.jobs[job] != v || finished {
			return
		}
		const marker = "NAGI_FOCUS_"
		part, _, found := strings.Cut(pending+chunk, marker)
		pending = ""
		if found {
			finished = true
		} else {
			for i := min(len(part), len(marker)-1); i > 0; i-- {
				if strings.HasSuffix(part, marker[:i]) {
					pending = marker[:i]
					part = part[:len(part)-i]
					break
				}
			}
		}
		if len(v.frame.Text)+len(part) > 32768 {
			delete(d.jobs, job)
			return
		}
		v.frame.Text += part
	}
	return appendText, closeDraft
}

// Snapshot copies one account's current attempts in one conversation.
// Snapshot 只复制指定账号和会话正在生成的各轮草稿。
func (d *Drafts) Snapshot(bot int64, conversation string) []Draft {
	d.mu.Lock()
	defer d.mu.Unlock()
	var frames []Draft
	for id, v := range d.jobs {
		if time.Now().After(v.until) {
			delete(d.jobs, id)
			continue
		}
		if v.bot == bot && v.conversation == conversation && v.frame.Text != "" {
			frames = append(frames, v.frame)
		}
	}
	return frames
}
