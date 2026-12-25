package page

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/text/encoding/simplifiedchinese"
)

const articleHTML = `<!doctype html><html><head><meta charset="utf-8">
<title>安全公告站 - 某产品发布安全更新</title>
<meta property="article:published_time" content="2026-12-21T08:00:00+08:00">
</head><body>
<nav><a href="/">首页</a> <a href="/list">列表</a></nav>
<article><h1>某产品发布安全更新</h1><div class="content">
<p>第一段正文,讲更新的背景,内容足够长以便参与评分,内容足够长以便参与评分。</p>
<p>第二段正文,讲受影响的版本,内容足够长以便参与评分,内容足够长以便参与评分。</p>
</div></article>
<footer>版权信息,版权信息,版权信息,版权信息,版权信息,版权信息</footer>
</body></html>`

// site 是测试站点:按路径返回不同响应,并统计每个路径收到的请求数。
type site struct {
	mu      sync.Mutex
	hits    map[string]int
	block   chan struct{} // /slow 在此等待,直到测试放行
	release sync.Once
}

func newSite(t *testing.T) (*site, string) {
	t.Helper()
	s := &site{hits: map[string]int{}, block: make(chan struct{})}
	srv := httptest.NewServer(s)
	t.Cleanup(func() { s.unblock(); srv.Close() })
	return s, srv.URL
}

// unblock 放行 /slow;可重复调用。
func (s *site) unblock() { s.release.Do(func() { close(s.block) }) }

func (s *site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.hits[r.URL.Path]++
	s.mu.Unlock()

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	switch r.URL.Path {
	case "/article":
		fmt.Fprint(w, articleHTML)
	case "/redirect":
		http.Redirect(w, r, "/article?utm_source=feed", http.StatusFound)
	case "/pdf":
		w.Header().Set("Content-Type", "application/pdf")
		fmt.Fprint(w, "%PDF-1.4")
	case "/404":
		http.Error(w, "not found", http.StatusNotFound)
	case "/403":
		http.Error(w, "forbidden", http.StatusForbidden)
	case "/500":
		http.Error(w, "boom", http.StatusInternalServerError)
	case "/empty":
		fmt.Fprint(w, `<html><body><div id="app"></div><script>render()</script></body></html>`)
	case "/slow":
		<-s.block
		fmt.Fprint(w, articleHTML)
	case "/gbk":
		w.Header().Set("Content-Type", "text/html; charset=gbk")
		encoded, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(
			`<html><head><meta charset="gbk"></head><body><div class="content">` +
				`<p>第一段中文正文,编码是国标,内容足够长以便参与评分,内容足够长以便参与评分。</p>` +
				`<p>第二段中文正文,编码是国标,内容足够长以便参与评分,内容足够长以便参与评分。</p>` +
				`</div></body></html>`))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Write(encoded)
	default:
		http.NotFound(w, r)
	}
}

// count 返回某路径收到的请求数。
func (s *site) count(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[path]
}

// total 返回收到的请求总数。
func (s *site) total() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.hits {
		n += c
	}
	return n
}

func TestReadArticle(t *testing.T) {
	s, base := newSite(t)

	page, err := New().Read(t.Context(), base+"/article#top")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if page.Title != "某产品发布安全更新" {
		t.Errorf("标题 = %q", page.Title)
	}
	for _, want := range []string{"某产品发布安全更新", "第一段正文", "第二段正文"} {
		if !strings.Contains(page.Text, want) {
			t.Errorf("正文应包含 %q,得到:\n%s", want, page.Text)
		}
	}
	if strings.Contains(page.Text, "首页") || strings.Contains(page.Text, "版权信息") {
		t.Errorf("正文不应包含导航或页脚,得到:\n%s", page.Text)
	}
	if want := time.Date(2026, 12, 21, 8, 0, 0, 0, time.FixedZone("CST", 8*3600)); !page.PublishedAt.Equal(want) {
		t.Errorf("发布时间 = %v,期望 %v", page.PublishedAt, want)
	}
	if page.URL != base+"/article" {
		t.Errorf("地址 = %q,期望规范化后的 %q", page.URL, base+"/article")
	}
	if page.Site != "127.0.0.1" {
		t.Errorf("站点 = %q", page.Site)
	}
	if n := s.count("/article"); n != 1 {
		t.Errorf("读取一个页面应只发起 1 次请求,实际 %d 次", n)
	}
}

func TestReadFollowsRedirect(t *testing.T) {
	_, base := newSite(t)

	page, err := New().Read(t.Context(), base+"/redirect")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if want := base + "/article"; page.URL != want {
		t.Errorf("最终地址 = %q,期望 %q(跟随跳转并去掉跟踪参数)", page.URL, want)
	}
	if page.Title != "某产品发布安全更新" {
		t.Errorf("应读到跳转目标的页面,标题 = %q", page.Title)
	}
}

func TestReadTruncatesText(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<html><body><div class="content">`)
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&b, "<p>第 %d 段,%s。</p>", i, strings.Repeat("正文内容很长,", 30))
	}
	b.WriteString(`</div></body></html>`)
	long := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, b.String())
	}))
	t.Cleanup(long.Close)

	page, err := New().Read(t.Context(), long.URL)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if n := len([]rune(page.Text)); n > MaxChars {
		t.Errorf("正文 %d 字符,超过上限 %d", n, MaxChars)
	}
	if !strings.HasSuffix(page.Text, "…") {
		t.Errorf("截断后应以省略号结尾,结尾为 %q", page.Text[max(0, len(page.Text)-20):])
	}
	if !strings.HasPrefix(page.Text, "第 0 段") {
		t.Errorf("应从正文开头保留,开头为 %q", page.Text[:min(20, len(page.Text))])
	}
}

// TestReadFailures 验证各类失败的处理:哪些记入可达性缓存,哪些不记。
// 判断依据是第二次读取:被记录的域名不再发起请求,直接返回 ErrUnreachable。
func TestReadFailures(t *testing.T) {
	cases := []struct {
		name     string
		path     string
		is       error  // 错误应满足 errors.Is
		asStatus int    // 非 0 时错误应是该状态码的 statusError
		contains string // 错误文案应包含
		blocked  bool   // 失败后域名是否被暂停
	}{
		{"页面不存在", "/404", nil, 404, "HTTP 404", false},
		{"访问被拒绝", "/403", nil, 403, "HTTP 403", true},
		{"服务端出错", "/500", nil, 500, "HTTP 500", true},
		{"不是网页", "/pdf", ErrNotHTML, 0, "application/pdf", false},
		{"没有正文", "/empty", ErrNoContent, 0, "没有抽取到正文", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, base := newSite(t)
			r := New()

			_, err := r.Read(t.Context(), base+tc.path)
			if err == nil {
				t.Fatal("应失败")
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Errorf("错误 = %v,应满足 errors.Is %v", err, tc.is)
			}
			var se *statusError
			if tc.asStatus != 0 {
				if !errors.As(err, &se) || se.code != tc.asStatus {
					t.Errorf("错误 = %v,应是 HTTP %d 的状态错误", err, tc.asStatus)
				}
			}
			if !strings.Contains(err.Error(), tc.contains) {
				t.Errorf("错误 = %q,应包含 %q", err, tc.contains)
			}

			_, err = r.Read(t.Context(), base+tc.path)
			hits := s.count(tc.path)
			if tc.blocked {
				if !errors.Is(err, ErrUnreachable) {
					t.Errorf("第二次读取应返回 ErrUnreachable,得到 %v", err)
				}
				if hits != 1 {
					t.Errorf("被暂停的域名不应再发起请求,实际收到 %d 次", hits)
				}
				if !strings.Contains(err.Error(), "后再试") {
					t.Errorf("错误应提示多久后再试,得到 %q", err)
				}
			} else {
				if hits != 2 {
					t.Errorf("不指向域名本身的失败不应暂停,应再次发起请求,实际收到 %d 次", hits)
				}
			}
		})
	}
}

func TestReadInvalidURL(t *testing.T) {
	s, _ := newSite(t)
	for _, raw := range []string{"", "not a url", "mailto:a@example.com", "/relative"} {
		_, err := New().Read(t.Context(), raw)
		if !errors.Is(err, ErrInvalidURL) {
			t.Errorf("Read(%q) 错误 = %v,期望 ErrInvalidURL", raw, err)
		}
	}
	if n := s.total(); n != 0 {
		t.Errorf("无效地址不应发起请求,实际收到 %d 次", n)
	}
}

func TestReadGBK(t *testing.T) {
	_, base := newSite(t)

	page, err := New().Read(t.Context(), base+"/gbk")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if !strings.Contains(page.Text, "第一段中文正文") || !strings.Contains(page.Text, "第二段中文正文") {
		t.Errorf("国标编码的页面应正确解码,得到:\n%s", page.Text)
	}
}

func TestReadConnectionRefused(t *testing.T) {
	// 起一个随即关掉的服务:它的地址会连接被拒绝
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	r := New()
	_, err := r.Read(t.Context(), closed.URL)
	if err == nil || !strings.Contains(err.Error(), "请求失败") {
		t.Fatalf("连接被拒绝应返回请求失败,得到 %v", err)
	}
	_, err = r.Read(t.Context(), closed.URL)
	if !errors.Is(err, ErrUnreachable) {
		t.Errorf("连不上的域名应被暂停,第二次读取得到 %v", err)
	}
}

func TestReadCanceledByCaller(t *testing.T) {
	s, base := newSite(t)

	r := New()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := r.Read(ctx, base+"/slow")
		done <- err
	}()

	// 等请求挂在服务端后再取消
	deadline := time.After(2 * time.Second)
	for s.count("/slow") == 0 {
		select {
		case <-deadline:
			t.Fatal("请求没有到达服务端")
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("错误 = %v,期望 context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("取消后 Read 没有及时返回")
	}

	// 调用方取消不代表域名有问题:放行后应能正常读取,而不是被暂停
	s.unblock()
	if _, err := r.Read(t.Context(), base+"/slow"); err != nil {
		t.Errorf("调用方取消不应记入可达性缓存,再次读取得到 %v", err)
	}
}

func TestReadSharedReachability(t *testing.T) {
	// 多个读取器共用一份缓存:一个域名失败后,另一个读取器也不再读取它
	reach := NewReachability()
	a, b := New(), New()
	a.reach, b.reach = reach, reach

	reach.MarkFailed("down.example.com")
	for i, r := range []*Reader{a, b} {
		if _, err := r.Read(t.Context(), "https://down.example.com/x"); !errors.Is(err, ErrUnreachable) {
			t.Errorf("读取器 %d 应读到共用的缓存,得到 %v", i, err)
		}
	}
}
