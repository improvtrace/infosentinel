package page

import (
	"testing"
	"time"
)

func TestReachability(t *testing.T) {
	start := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	newCache := func() (*Reachability, *time.Time) {
		now := start
		c := NewReachability()
		c.now = func() time.Time { return now }
		return c, &now
	}

	t.Run("未记录的域名不暂停", func(t *testing.T) {
		c, _ := newCache()
		if got := c.Remaining("a.example.com"); got != 0 {
			t.Errorf("未记录的域名应返回 0,得到 %v", got)
		}
	})

	t.Run("失败后在有效期内暂停", func(t *testing.T) {
		c, now := newCache()
		c.MarkFailed("A.Example.com")

		if got := c.Remaining("a.example.COM"); got != ReachabilityTTL {
			t.Errorf("刚失败时剩余时间应为整个有效期,得到 %v", got)
		}
		*now = start.Add(6 * time.Hour)
		if got := c.Remaining("a.example.com"); got != 18*time.Hour {
			t.Errorf("6 小时后应剩 18 小时,得到 %v", got)
		}
	})

	t.Run("过期后恢复并清除记录", func(t *testing.T) {
		c, now := newCache()
		c.MarkFailed("a.example.com")
		c.MarkFailed("b.example.com")

		*now = start.Add(ReachabilityTTL + time.Second)
		if got := c.Remaining("a.example.com"); got != 0 {
			t.Errorf("过期后应返回 0,得到 %v", got)
		}
		if _, ok := c.down["a.example.com"]; ok {
			t.Error("过期记录应被清除")
		}
		if _, ok := c.down["b.example.com"]; !ok {
			t.Error("未被查询的记录不应受影响")
		}
	})

	t.Run("不同域名互不影响", func(t *testing.T) {
		c, _ := newCache()
		c.MarkFailed("a.example.com")
		if got := c.Remaining("b.example.com"); got != 0 {
			t.Errorf("其他域名不应被暂停,得到 %v", got)
		}
		if got := c.Remaining("example.com"); got != 0 {
			t.Errorf("父域名不应被子域名的失败影响,得到 %v", got)
		}
	})

	t.Run("再次失败重新计时", func(t *testing.T) {
		c, now := newCache()
		c.MarkFailed("a.example.com")
		*now = start.Add(20 * time.Hour)
		c.MarkFailed("a.example.com")
		*now = start.Add(23 * time.Hour)
		if got := c.Remaining("a.example.com"); got != 21*time.Hour {
			t.Errorf("第二次失败应从 20 小时处重新计时,23 小时时剩 21 小时,得到 %v", got)
		}
	})

	t.Run("nil 指针与零值可直接使用", func(t *testing.T) {
		var nilCache *Reachability
		nilCache.MarkFailed("a.example.com")
		if got := nilCache.Remaining("a.example.com"); got != 0 {
			t.Errorf("nil 缓存不应暂停任何域名,得到 %v", got)
		}

		zero := &Reachability{}
		zero.MarkFailed("a.example.com")
		if got := zero.Remaining("a.example.com"); got <= 0 || got > ReachabilityTTL {
			t.Errorf("零值缓存应按默认有效期工作,得到 %v", got)
		}
	})
}
