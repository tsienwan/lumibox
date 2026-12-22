package gateway

import (
	"cmp"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/notify"
	"github.com/tsienwan/lumibox/internal/settings"
	"github.com/tsienwan/lumibox/internal/traffic"
)

// trafficDays 是流量图看多少天。
const trafficDays = 30

// trafficRow 是按存储、用户或入口分开的一行。name 为空表示已经删掉了（id 是 0 时是访客、不知道的存储）。
type trafficRow struct {
	ID   int64  `json:"id,omitempty"`
	Name string `json:"name"`
	traffic.Bytes
}

type trafficSplit struct {
	Sources  []trafficRow `json:"sources"`
	Storages []trafficRow `json:"storages"`
	Users    []trafficRow `json:"users"`
}

// handleTraffic 返回最近 30 天每天的流量、这个月的合计，以及这个月分别是谁、哪个存储用掉的。
func (s *Server) handleTraffic(w http.ResponseWriter, _ *http.Request, _ *auth.User) error {
	days, err := s.Traffic.Days(trafficDays)
	if err != nil {
		return err
	}
	_, month, err := s.Traffic.Month()
	if err != nil {
		return err
	}
	today := s.Traffic.Today()
	by, err := s.trafficSplit(today.AddDate(0, 0, 1-today.Day()))
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]any{"days": days, "month": month, "by": by, "zone": s.Traffic.Zone().String()})
}

func (s *Server) trafficSplit(from time.Time) (out trafficSplit, err error) {
	list, err := s.Traffic.Totals(from)
	if err != nil {
		return out, err
	}
	users, err := s.Auth.ListUsers()
	if err != nil {
		return out, err
	}
	names := map[int64]string{}
	for _, u := range users {
		names[u.ID] = u.Name
	}
	group := func(of func(traffic.Total) (int64, string)) []trafficRow {
		rows := []trafficRow{}
		for _, t := range list {
			id, name := of(t)
			i := slices.IndexFunc(rows, func(r trafficRow) bool { return r.ID == id && r.Name == name })
			if i < 0 {
				i, rows = len(rows), append(rows, trafficRow{ID: id, Name: name})
			}
			rows[i].In += t.In
			rows[i].Out += t.Out
		}
		slices.SortStableFunc(rows, func(a, b trafficRow) int { return cmp.Compare(b.In+b.Out, a.In+a.Out) })
		return rows
	}
	out.Sources = group(func(t traffic.Total) (int64, string) { return 0, string(t.Source) })
	out.Storages = group(func(t traffic.Total) (int64, string) { p, _ := s.FS.MountPath(t.Loc); return t.Loc, p })
	out.Users = group(func(t traffic.Total) (int64, string) { return t.User, names[t.User] })
	return out, nil
}

// applyTrafficZone 让“按哪个时区算一天”生效。
func (s *Server) applyTrafficZone() {
	zone := time.Local
	if tz := s.Settings.Traffic().TZ; tz != "" {
		if l, err := time.LoadLocation(tz); err == nil {
			zone = l
		}
	}
	s.trafficZone.Store(zone)
}

// checkTraffic 在流量写进库之后看看这个月的用量：到了提醒线、用完了各发一次通知。
func (s *Server) checkTraffic() {
	q := s.Settings.Traffic()
	if q.QuotaGB == 0 {
		return
	}
	month, b, err := s.Traffic.Month()
	if err != nil {
		s.Log.Warn("读取流量统计失败", "err", err)
		return
	}
	used, quota := b.Out, q.QuotaGB<<30
	if q.Count == settings.CountBoth {
		used += b.In
	}
	pct := int(float64(used) / float64(quota) * 100)
	now := settings.TrafficNotice{Month: month}
	switch {
	case pct >= 100:
		now.Level = 100
	case pct >= q.Alert:
		now.Level = q.Alert
	}
	last := s.Settings.TrafficNotice()
	if now == last || now.Level == 0 && last.Level == 0 {
		return
	}
	if err := s.Settings.SetTrafficNotice(now); err != nil {
		s.Log.Warn("保存流量提醒的进度失败", "err", err)
		return
	}
	if last.Month == month && now.Level <= last.Level { // 额度改大了：到了新的线再提醒
		return
	}
	title := "本月流量用了 {pct}%"
	if now.Level == 100 {
		title = "本月流量用完了"
	}
	s.Notify.Send(notify.Traffic, "", 0, "/@settings?s=traffic", title, "已经用了 {used}，每月额度是 {quota}。这里只算经过 Lumibox 的文件内容，服务商那边的数字会大一些。",
		"pct", strconv.Itoa(pct), "used", sizeText(used), "quota", sizeText(quota))
}
