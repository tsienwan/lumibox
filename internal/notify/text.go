package notify

import "strings"

// Langs 是通知能用的语言。
var Langs = []string{"zh-CN", "en"}

// english 是通知文字的英文，键是中文原文。
var english = map[string]string{
	"测试通知": "Test notification",
	"看到这条说明通知已经接通。":        "If you can read this, notifications are working.",
	"这一小时同类的通知太多，后面的先不发了。": "Too many notifications of this kind in the past hour. The rest are held back.",
	"存储连不上":    "Storage unreachable",
	"存储恢复了":    "Storage is back",
	"{list}":   "{list}",
	"{kind}失败": "{kind} failed",
	"{title}\n提交的人：{user}\n原因：{err}":     "{title}\nSubmitted by: {user}\nReason: {err}",
	"离线下载完成":                             "Offline download finished",
	"{name}\n保存在 {dst}\n提交的人：{user}":     "{name}\nSaved to {dst}\nSubmitted by: {user}",
	"有人用链接传来了文件":                         "Files received",
	"{title}：{n} 个文件，共 {size}\n存在 {dst}": "{title}: {n} files, {size} in total\nSaved to {dst}",
	"有人连着猜密码":                            "Repeated failed sign-ins",
	"来自 {ip} 的验证连着 {n} 次没有通过，这个地址已暂停 {min} 分钟。不是你自己的话，看看操作记录。": "{n} failed attempts in a row from {ip}. The address is blocked for {min} minutes. If this wasn't you, check the activity log.",
	"本月流量用了 {pct}%": "{pct}% of this month's traffic used",
	"本月流量用完了":       "This month's traffic is used up",
	"已经用了 {used}，每月额度是 {quota}。这里只算经过 Lumibox 的文件内容，服务商那边的数字会大一些。": "{used} used of the monthly {quota}. This only counts file content passing through Lumibox; your provider's figure will be somewhat higher.",
	"同步停下来等你确认": "Sync paused for your confirmation",
	"{title}\n要从目标里删 {n} 个文件，比平常多，先一个都没删。在“定时任务”里看过是哪些再决定。": "{title}\n{n} files would be deleted from the destination, more than usual, so nothing was deleted yet. Review them under Schedules and decide.",
	"复制": "Copy", "移动": "Move", "批量重命名": "Batch rename", "解压": "Extraction", "压缩": "Compression", "离线下载": "Offline download", "建立索引": "Indexing", "清空回收站": "Emptying the trash", "占用分析": "Space analysis", "找重复文件": "Duplicate search", "算校验值": "Checksums", "备份": "Backup", "同步": "Sync",
}

// Tr 把一句固定的文字换成通知的语言，填在别的通知里用。
func (n *Notifier) Tr(s string, args ...string) string { return tr(n.set.Notify().Lang, s, args...) }

// tr 翻译并填上占位符。
func tr(lang, s string, args ...string) string {
	if lang == "en" {
		if e, ok := english[s]; ok {
			s = e
		}
	}
	pairs := make([]string, 0, len(args))
	for i := 0; i+1 < len(args); i += 2 {
		pairs = append(pairs, "{"+args[i]+"}", args[i+1])
	}
	return strings.NewReplacer(pairs...).Replace(s)
}
