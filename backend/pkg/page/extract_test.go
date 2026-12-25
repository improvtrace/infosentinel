package page

import (
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
)

// testHost 是测试文档所在的主机名。
const testHost = "www.example.com"

// parseDoc 解析 HTML 文档,解析失败时终止测试。
func parseDoc(t *testing.T, doc string) *html.Node {
	t.Helper()
	n, err := html.Parse(strings.NewReader(doc))
	if err != nil {
		t.Fatalf("解析测试文档: %v", err)
	}
	return n
}

// 长段落:重复到足够参与评分(至少 minParagraphChars 个字符),带逗号。
func para(text string) string {
	return "<p>" + strings.Repeat(text, 5) + "</p>"
}

const head = `<!doctype html><html><head>
<title>安全公告站 - 某产品发布安全更新</title>
<meta property="og:title" content="某产品发布安全更新">
<meta property="article:published_time" content="2026-12-21T08:00:00+08:00">
</head>`

// 标准文章页:页眉导航、侧栏、相关阅读、页脚都是干扰项。
// articlePage 由函数拼接,所以是变量而不是常量。
var articlePage = head + `<body>
<header><nav><a href="/">首页</a> <a href="/list">列表</a> <a href="/about">关于</a></nav></header>
<div class="layout">
  <aside class="sidebar"><div class="widget">` + para("侧栏热门文章的标题,") + `</div></aside>
  <main>
    <article>
      <h1>某产品发布安全更新</h1>
      <div class="content">
        <p>第一段正文,讲更新的背景,内容足够长以便参与评分,内容足够长以便参与评分。</p>
        <p>第二段正文,讲受影响的版本,内容足够长以便参与评分,内容足够长以便参与评分。</p>
      </div>
    </article>
    <section class="related">` + para("相关阅读的标题,") + `</section>
  </main>
</div>
<footer>` + para("版权信息,") + `</footer>
</body></html>`

func TestExtractArticle(t *testing.T) {
	title, published, text := extract(parseDoc(t, articlePage), testHost)

	if title != "某产品发布安全更新" {
		t.Errorf("标题 = %q,期望取正文里的 h1", title)
	}
	if want := time.Date(2026, 12, 21, 8, 0, 0, 0, time.FixedZone("CST", 8*3600)); !published.Equal(want) {
		t.Errorf("发布时间 = %v,期望 %v", published, want)
	}
	for _, want := range []string{"第一段正文", "第二段正文"} {
		if !strings.Contains(text, want) {
			t.Errorf("正文应包含 %q,得到:\n%s", want, text)
		}
	}
	for _, noise := range []string{"首页", "侧栏热门文章", "相关阅读", "版权信息"} {
		if strings.Contains(text, noise) {
			t.Errorf("正文不应包含 %q,得到:\n%s", noise, text)
		}
	}
	if i, j := strings.Index(text, "第一段正文"), strings.Index(text, "第二段正文"); i > j {
		t.Errorf("正文顺序不应颠倒:\n%s", text)
	}
}

func TestExtract(t *testing.T) {
	cases := []struct {
		name      string
		doc       string
		wantTitle string
		wantText  []string // 正文应包含的片段,按出现顺序
		notText   []string // 正文不应包含的片段
		wantTime  time.Time
	}{
		{
			name: "正文拆成多个并排的容器时合并",
			doc: `<html><body><div id="wrap">
  <div class="menu"><a href="/">首页</a></div>
  <div class="post">` + para("第一部分正文,") + `</div>
  <div class="post">` + para("第二部分正文,") + `</div>
  <div class="post"><h3>小节标题</h3>` + para("第三部分正文,") + `</div>
</div></body></html>`,
			wantText: []string{"第一部分正文", "第二部分正文", "小节标题", "第三部分正文"},
			notText:  []string{"首页"},
		},
		{
			name: "评论区不计入正文",
			doc: `<html><body><div class="content">` + para("正文内容,") + `</div>
  <div id="comments" class="comment-list">` + para("网友评论的内容,") + `</div></body></html>`,
			wantText: []string{"正文内容"},
			notText:  []string{"网友评论"},
		},
		{
			name: "链接为主的段落不算正文",
			doc: `<html><body><div class="content">` + para("真正的正文,") + `</div>
  <div class="links"><p><a href="/a">` + strings.Repeat("友情链接的标题,", 4) + `</a></p></div></body></html>`,
			wantText: []string{"真正的正文"},
			notText:  []string{"友情链接"},
		},
		{
			name: "没有段落标签的页面退回语义容器",
			doc: `<html><head><title>通告列表</title></head><body>
  <header><nav>首页 列表 关于</nav></header>
  <main><div>第一行通告内容<br>第二行通告内容<br>第三行通告内容,再补一句让它够长,再补一句让它够长。</div></main>
  <footer>版权所有 联系我们</footer>
</body></html>`,
			wantTitle: "通告列表",
			wantText:  []string{"第一行通告内容\n第二行通告内容"},
			notText:   []string{"首页", "版权所有"},
		},
		{
			name:     "段落直接放在 body 里",
			doc:      `<html><body>` + para("直接放在页面里的正文,") + `</body></html>`,
			wantText: []string{"直接放在页面里的正文"},
		},
		{
			name: "作者信息与分享按钮被清掉",
			doc: `<html><body><div class="content">
  <div class="share"><a href="/wb">分享到微博</a><a href="/wx">微信</a></div>
  ` + para("正文内容,") + `
  <div class="editor">责任编辑:张三</div>
  ` + para("更多的正文,") + `
</div></body></html>`,
			wantText: []string{"正文内容", "更多的正文"},
			notText:  []string{"分享到微博", "责任编辑"},
		},
		{
			name: "标题、图表与正文里的列表保留",
			doc: `<html><body><div class="content">
  <h2>背景</h2>` + para("正文内容,") + `
  <figure><img src="x.png"><figcaption>示意图</figcaption></figure>
  <ul><li>要点一</li><li>要点二</li></ul>
  <ol class="related-links"><li><a href="/1">相关文章一的标题</a></li></ol>
</div></body></html>`,
			wantText: []string{"背景", "正文内容", "示意图", "• 要点一"},
			notText:  []string{"相关文章一"},
		},
		{
			name:     "段落都太短时不评分,退回整页",
			doc:      `<html><body><div class="content"><p>短句一</p><p>短句二</p></div></body></html>`,
			wantText: []string{"短句一", "短句二"},
		},
		{
			name: "标题是正文容器的上一个兄弟节点时并入正文",
			doc: `<html><body><article>
  <h1>文章标题</h1>
  <div class="content">` + para("正文内容,") + `</div>
  <div class="tags">标签一 标签二</div>
</article></body></html>`,
			wantTitle: "文章标题",
			wantText:  []string{"文章标题", "正文内容"},
			notText:   []string{"标签一"},
		},
		{
			name: "文章头部容器并入正文",
			doc: `<html><body><main>
  <header><h1>带署名与时间的通告</h1><span>作者:张三</span><time datetime="2026-12-21">昨天</time></header>
  <div class="content">` + para("正文内容,") + `</div>
</main></body></html>`,
			wantTitle: "带署名与时间的通告",
			wantText:  []string{"带署名与时间的通告", "正文内容"},
			wantTime:  time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC),
		},
		{
			name: "标题与时间行在正文容器上方,且与它隔着节点(新闻页的常见排法)",
			doc: `<html><head><title>某会议将举行-新闻网</title></head><body>
<div class="layout"><div class="content_left">
  <h1 class="content_title">某会议将举行</h1>
  <div class="content_time"> 2026年12月23日 15:40 来源:新华网 </div>
  <div class="left_zw">
    <p>中新网北京12月23日电 (记者 张三)正文第一段,内容足够长以便参与评分,内容足够长以便参与评分。</p>
    <p>正文第二段,内容足够长以便参与评分,内容足够长以便参与评分。</p>
  </div>
</div></div></body></html>`,
			wantTitle: "某会议将举行",
			wantText:  []string{"某会议将举行", "正文第一段", "正文第二段"},
			notText:   []string{"来源:新华网"},
			wantTime:  time.Date(2026, 12, 23, 15, 40, 0, 0, time.UTC),
		},
		{
			name: "文章头部没有时间时,不拿正文里的日期充当发布时间",
			doc: `<html><body><div class="content"><h1>新规发布</h1>
  <p>新规自2026年1月1日起施行,正文内容足够长以便参与评分,正文内容足够长以便参与评分。</p>
</div></body></html>`,
			wantTime: time.Time{},
		},
		{
			name: "页面声明的发布时间优先于头部的时间行",
			doc: `<html><head><meta property="article:published_time" content="2026-12-21T08:00:00Z"></head><body>
  <h1>公告</h1><div class="time">2026年12月23日 09:00</div>
  <div class="content"><p>正文内容,内容足够长以便参与评分,内容足够长以便参与评分。</p></div>
</body></html>`,
			wantTime: time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC),
		},
		{
			name: "没有 h1 时取 title 并去掉末尾的站名",
			doc: `<html><head><title>某产品发布安全更新 - Example安全门户</title></head><body><div class="content">
  ` + para("正文内容,") + `
</div></body></html>`,
			wantTitle: "某产品发布安全更新",
		},
		{
			name: "title 末段不含站名时不动标题",
			doc: `<html><head><title>Python 3.13 - What's New</title></head><body><div class="content">
  ` + para("正文内容,") + `
</div></body></html>`,
			wantTitle: "Python 3.13 - What's New",
		},
		{
			name: "命名像时间的元素兜底发布时间",
			doc: `<html><head><title>全景图发布 - Example网</title></head><body>
  <div class="content">` + para("正文内容,") + `</div>
  <div class="author-info"><span class="author">张三</span><span class="date"><svg viewBox="0 0 1 1"></svg>2021-12-08</span></div>
</body></html>`,
			wantTitle: "全景图发布",
			wantTime:  time.Date(2021, 12, 8, 0, 0, 0, 0, time.UTC),
			notText:   []string{"张三"},
		},
		{
			name:      "标题依次取正文 h1、og:title、title",
			doc:       `<html><head><title>页面标题</title></head><body><main>` + para("正文内容,") + `</main></body></html>`,
			wantTitle: "页面标题",
			wantText:  []string{"正文内容"},
		},
		{
			name:      "og:title 优先于 title",
			doc:       `<html><head><title>站点名 | 分享标题</title><meta property="og:title" content="分享标题"></head><body><div class="content">` + para("正文内容,") + `</div></body></html>`,
			wantTitle: "分享标题",
		},
		{
			name:     "发布时间取结构化数据",
			doc:      `<html><head><script type="application/ld+json">{"@type":"NewsArticle","datePublished":"2026-12-20T10:00:00Z","author":{"name":"x"}}</script></head><body><div class="content">` + para("正文内容,") + `</div></body></html>`,
			wantTime: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC),
		},
		{
			name:     "发布时间取 time 元素的中文写法",
			doc:      `<html><body><div class="content"><time datetime="2026年12月19日 08:30">昨天</time>` + para("正文内容,") + `</div></body></html>`,
			wantTime: time.Date(2026, 12, 19, 8, 30, 0, 0, time.UTC),
		},
		{
			name:     "没有发布时间时为零值",
			doc:      `<html><body><div class="content">` + para("正文内容,") + `</div></body></html>`,
			wantTime: time.Time{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			title, published, text := extract(parseDoc(t, tc.doc), testHost)

			if tc.wantTitle != "" && title != tc.wantTitle {
				t.Errorf("标题 = %q,期望 %q", title, tc.wantTitle)
			}
			if !published.Equal(tc.wantTime) {
				t.Errorf("发布时间 = %v,期望 %v", published, tc.wantTime)
			}
			last := -1
			for _, want := range tc.wantText {
				i := strings.Index(text, want)
				if i < 0 {
					t.Errorf("正文应包含 %q,得到:\n%s", want, text)
					continue
				}
				if i < last {
					t.Errorf("正文片段 %q 的顺序不对:\n%s", want, text)
				}
				last = i
			}
			for _, noise := range tc.notText {
				if strings.Contains(text, noise) {
					t.Errorf("正文不应包含 %q,得到:\n%s", noise, text)
				}
			}
		})
	}
}

func TestParseTime(t *testing.T) {
	cst := time.FixedZone("CST", 8*3600)
	cases := []struct {
		name string
		in   string
		want time.Time
	}{
		{"RFC3339 带时区", "2026-12-21T08:00:00+08:00", time.Date(2026, 12, 21, 8, 0, 0, 0, cst)},
		{"RFC3339 的 Z", "2026-12-21T00:00:00Z", time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)},
		{"不带时区按 UTC", "2026-12-21 08:00:00", time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)},
		{"只有日期", "2026-12-21", time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)},
		{"中文日期", "2026年12月21日 08:00", time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)},
		{"英文月份", "Dec 21, 2026", time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)},
		{"RFC1123", "Sun, 21 Dec 2026 08:00:00 GMT", time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)},
		{"首尾空白", "  2026-12-21 ", time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)},
		{"年份不可信", "0001-01-01T00:00:00Z", time.Time{}},
		{"不是时间", "3 天前", time.Time{}},
		{"空串", "", time.Time{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseTime(tc.in); !got.Equal(tc.want) {
				t.Errorf("parseTime(%q) = %v,期望 %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestCleanTitle(t *testing.T) {
	cases := []struct {
		name  string
		title string
		host  string
		want  string
	}{
		{"去掉一段站名", "某产品发布安全更新 - Example安全门户", "www.example.com", "某产品发布安全更新"},
		{"栏目与站名各带站名时最多去两段", "全景图发布 | Example咨询 - Example安全门户", "www.example.com", "全景图发布"},
		{"末段不含站名时不动", "Python 3.13 - What's New", "www.example.com", "Python 3.13 - What's New"},
		{"站名出现在标题前部时不动", "Example 安全公告第三期", "www.example.com", "Example 安全公告第三期"},
		{"主机名不是常规域名时不动", "公告标题 - 某站", "127.0.0.1:8080", "公告标题 - 某站"},
		{"站名按域名的原文匹配,匹配不上就不动", "公告标题 - 某站", "www.xn--fiqs8s.cn", "公告标题 - 某站"},
		{"没有分隔符时不动", "Example安全门户公告", "www.example.com", "Example安全门户公告"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := cleanTitle(tc.title, tc.host); got != tc.want {
				t.Errorf("cleanTitle(%q, %q) = %q,期望 %q", tc.title, tc.host, got, tc.want)
			}
		})
	}
}

func TestSiteLabel(t *testing.T) {
	cases := []struct {
		name string
		host string
		want string
	}{
		{"去掉 www 与顶级域名", "www.freebuf.com", "freebuf"},
		{"多级域名取主标签", "news.chinanews.com.cn", "news"},
		{"带端口", "example.com:8443", "example"},
		{"IPv6", "[::1]:8080", ""},
		{"IPv4", "127.0.0.1", ""},
		{"只有主机名", "localhost", ""},
		{"空串", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := siteLabel(tc.host); got != tc.want {
				t.Errorf("siteLabel(%q) = %q,期望 %q", tc.host, got, tc.want)
			}
		})
	}
}
