package ai

// The assistant's system prompt (English instructions, answers in Simplified Chinese; prompt.txt). Two parts: the
// stable prompt (cached across turns: changes only with 隐藏内容) is agentd's custom system prompt; the per-turn
// context (time, memory, recent chats, screen) goes in front of the question. Platform knowledge is disclosed
// progressively: the prompt carries only the index (one line per topic), read_knowledge loads a topic's document
// (knowledge/<topic>.md) when a question needs it. Documents are generic; live values come from platform_status.

import (
	"embed"
	"os"
	"strings"
	"time"
)

//go:embed prompt.txt
var promptText string

//go:embed knowledge/*.md
var knowledgeFS embed.FS

type topic struct{ key, desc string }

var topics = []topic{
	{"platform", "整体架构：App / 后端 / 115 / OpenList / Emby 怎么配合，媒体库目录规则"},
	{"ingest", "入库流水线：六步、每个状态的含义、失败怎么回滚、主人能在任务详情里做什么"},
	{"subscriptions", "订阅：怎么自动追更、身份去重、自动订阅新番、缺集"},
	{"emby", "Emby 媒体库与播放：strm 302 播放、刮削与刷新、库里有没有、观看记录的范围"},
	{"selection", "选片策略：画质/体积/字幕/字幕组规则，excluded 和评分从哪来"},
	{"app", "App 里各功能在哪、去哪操作、回答里可用的页面链接"},
	{"troubleshooting", "常见问题怎么判断：卡 0%、no-video、没刮削、缺集、播放失败"},
	{"api", "影库服务端全部接口（app_api 用）：Emby 条目元数据和文件、入库任务操作、115 和 qB、统计、健康、订阅、反馈"},
	{"adult", "AV / 里番 的索引、入库和刮削（只在隐藏内容开着时）"},
}

func topicKeys() []string {
	out := make([]string, len(topics))
	for i, t := range topics {
		out[i] = t.key
	}
	return out
}

func readKnowledge(key string) string {
	b, err := knowledgeFS.ReadFile("knowledge/" + key + ".md")
	if err != nil {
		return ""
	}
	return string(b)
}

func knowledgeIndex(adult bool) string {
	var lines []string
	for _, t := range topics {
		if adult || t.key != "adult" {
			lines = append(lines, "- "+t.key+": "+t.desc)
		}
	}
	return strings.Join(lines, "\n")
}

func stablePrompt(adult bool) string {
	line := "- Adult content is off: do not search or discuss adult catalogs."
	if adult {
		line = "- Adult catalogs (the 隐藏内容 switch is on; call it 隐藏内容 when talking to the owner): catalog_list / catalog_item (javdb, jable, hanime, emby-av)."
	}
	return strings.NewReplacer("{{KNOWLEDGE}}", knowledgeIndex(adult), "{{ADULT}}", line).Replace(promptText)
}

// zone is the owner's clock (TZ, default Asia/Shanghai): the prompt's "Now" and the tools' dates line up.
func zone() *time.Location {
	name := os.Getenv("TZ")
	if name == "" {
		name = "Asia/Shanghai"
	}
	if l, err := time.LoadLocation(name); err == nil {
		return l
	}
	return time.FixedZone("CST", 8*3600)
}

// turnContext is what goes in front of the question: time, memory, recent chats, the screen.
func turnContext(now time.Time, profile, recalled []Memory, recent []recentChat, screen string) string {
	var b strings.Builder
	b.WriteString("Now: " + now.In(zone()).Format("2006/1/2 15:04:05") + "\n<profile>\n")
	if len(profile) == 0 {
		b.WriteString("(empty — learn the owner's taste and save it)")
	}
	for i, m := range profile {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(memLine(m))
	}
	b.WriteString("\n</profile>\n<recalled>\n")
	if len(recalled) == 0 {
		b.WriteString("(nothing relevant)")
	}
	for i, m := range recalled {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(memLine(m))
	}
	b.WriteString("\n</recalled>\n<recent_conversations>\n")
	if len(recent) == 0 {
		b.WriteString("(none)")
	}
	for i, c := range recent {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("[" + str(float64(c.ID)) + "] " + c.Updated + " " + c.Title)
	}
	b.WriteString("\n</recent_conversations>")
	if screen != "" {
		b.WriteString("\n<screen>The owner opened you from: " + screen + "</screen>")
	}
	return b.String()
}
