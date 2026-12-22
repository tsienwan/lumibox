package schedule

import (
	"errors"
	"time"
	_ "time/tzdata" // 容器镜像里没有时区数据，带上一份
)

// When 是多久跑一次。
type When struct {
	Every   string `json:"every"`           // hour、day、week、month
	Hours   int    `json:"hours,omitempty"` // 每几小时（every 为 hour）：1、2、3、4、6、8、12，从 0 点算起
	At      string `json:"at,omitempty"`    // 几点几分，例如 03:00（除每几小时以外）
	Weekday int    `json:"weekday"`         // 星期几（every 为 week），0 是星期日
	Day     int    `json:"day,omitempty"`   // 几号（every 为 month）；这个月没有这一天时用最后一天
	TZ      string `json:"tz"`              // 时区，例如 Asia/Shanghai
}

// 频率。
const (
	Hourly  = "hour"
	Daily   = "day"
	Weekly  = "week"
	Monthly = "month"
)

var errWhen = errors.New("时间设置不对")

// Check 检查设置，并把用不到的字段清掉。
func (w *When) Check() error {
	if _, err := time.LoadLocation(w.TZ); err != nil || w.TZ == "" || w.TZ == "Local" {
		return errors.New("不认识的时区")
	}
	c := When{Every: w.Every, TZ: w.TZ}
	if w.Every == Hourly {
		if w.Hours < 1 || w.Hours > 12 || 24%w.Hours != 0 {
			return errWhen
		}
		c.Hours = w.Hours
		*w = c
		return nil
	}
	if _, err := time.Parse("15:04", w.At); err != nil || len(w.At) != 5 {
		return errWhen
	}
	c.At = w.At
	switch w.Every {
	case Daily:
	case Weekly:
		if w.Weekday < 0 || w.Weekday > 6 {
			return errWhen
		}
		c.Weekday = w.Weekday
	case Monthly:
		if w.Day < 1 || w.Day > 31 {
			return errWhen
		}
		c.Day = w.Day
	default:
		return errWhen
	}
	*w = c
	return nil
}

// Next 返回 after 之后的第一次。夏令时跳过的钟点就近挪一小时，重复的钟点只跑一次。
func (w When) Next(after time.Time) time.Time {
	loc, err := time.LoadLocation(w.TZ)
	if err != nil {
		loc = time.UTC
	}
	t := after.In(loc)
	if w.Every == Hourly {
		n := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, loc)
		for i := 0; i < 48; i++ {
			n = n.Add(time.Hour)
			if n.After(after) && n.Hour()%max(1, w.Hours) == 0 {
				return n
			}
		}
		return n
	}
	at, _ := time.Parse("15:04", w.At)
	for d := 0; d < 70; d++ {
		n := time.Date(t.Year(), t.Month(), t.Day()+d, at.Hour(), at.Minute(), 0, 0, loc)
		// 日子按没有顺延的日期算，不受夏令时影响。
		day := time.Date(t.Year(), t.Month(), t.Day()+d, 12, 0, 0, 0, time.UTC)
		switch w.Every {
		case Weekly:
			if int(day.Weekday()) != w.Weekday {
				continue
			}
		case Monthly:
			last := time.Date(day.Year(), day.Month()+1, 0, 12, 0, 0, 0, time.UTC).Day()
			if day.Day() != min(w.Day, last) {
				continue
			}
		}
		if n.After(after) {
			return n
		}
	}
	return after.Add(24 * time.Hour)
}
