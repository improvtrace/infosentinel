package htmltext

import "testing"

func TestStrip(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"纯文本原样返回", "hello", "hello"},
		{"去掉行内标签", "a <b>bold</b> and <a href=\"/x\">link</a>", "a bold and link"},
		{"解码实体", "Tom &amp; Jerry &lt;3 &quot;q&quot; &#20013;", `Tom & Jerry <3 "q" 中`},
		{"块级标签换成空格", "<p>第一段</p><p>第二段</p>", "第一段 第二段"},
		{"行内标签两侧不引入空格", "中<b>加粗</b>文", "中加粗文"},
		{"换行标签换成空格", "a<br>b", "a b"},
		{"连续空白压缩", "a\n\n\t b   c", "a b c"},
		{"脚本内容丢弃", "before<script>var x = '<p>not text</p>';</script>after", "beforeafter"},
		{"样式内容丢弃", "before<style>.a { color: red }</style>after", "beforeafter"},
		{"注释丢弃", "a<!-- hidden -->b", "ab"},
		{"列表项带项目符号", "<ul><li>一</li><li>二</li></ul>", "• 一 • 二"},
		{"首尾空白去掉", "  <p> x </p>  ", "x"},
		{"空串", "", ""},
		{"只有标签", "<div></div>", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Strip(tc.in); got != tc.want {
				t.Errorf("Strip(%q) = %q,期望 %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestText(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "段落之间换行",
			in:   "<h2>标题</h2><p>第一段。</p><p>第二段。</p>",
			want: "标题\n\n第一段。\n\n第二段。",
		},
		{
			name: "段内空白压缩成空格",
			in:   "<p>词一\n  词二\t词三</p>",
			want: "词一 词二 词三",
		},
		{
			name: "多于一个空行压成一个",
			in:   "<p>a</p>\n\n\n\n<div></div>\n\n<p>b</p>",
			want: "a\n\nb",
		},
		{
			name: "换行标签保留为行",
			in:   "<p>第一行<br>第二行</p>",
			want: "第一行\n第二行",
		},
		{
			name: "列表每项一行",
			in:   "<ul><li>甲</li><li>乙</li></ul>",
			want: "• 甲\n• 乙",
		},
		{
			name: "脚本与样式丢弃",
			in:   "<p>正文</p><script>track()</script><style>p{}</style>",
			want: "正文",
		},
		{
			name: "嵌套分节",
			in:   "<article><section><p>一</p></section><section><p>二</p></section></article>",
			want: "一\n\n二",
		},
		{"空串", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Text(tc.in); got != tc.want {
				t.Errorf("Text(%q) = %q,期望 %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestTruncate(t *testing.T) {
	cases := []struct {
		name string
		in   string
		max  int
		want string
	}{
		{"不超长原样返回", "短文本", 10, "短文本"},
		{"恰好等长不截断", "一二三四", 4, "一二三四"},
		{"按字符数而不是字节数截断", "一二三四五", 4, "一二三…"},
		{"靠后的空白处断开", "aaa bbb ccc ddd", 12, "aaa bbb…"},
		{"靠前的空白处不作为断点", "a bbbb cccc dddd", 12, "a bbbb cccc…"},
		{"上限不是正数时原样返回", "任意", 0, "任意"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Truncate(tc.in, tc.max); got != tc.want {
				t.Errorf("Truncate(%q, %d) = %q,期望 %q", tc.in, tc.max, got, tc.want)
			}
		})
	}
}
