package urlnorm

import "testing"

func TestCanonical(t *testing.T) {
	cases := []struct {
		name string
		base string
		ref  string
		want string
	}{
		// Case and port
		{"scheme and host lowercased", "", "HTTPS://News.Example.COM/a", "https://news.example.com/a"},
		{"default port removed", "", "https://example.com:443/a?b=1", "https://example.com/a?b=1"},
		{"non-default port kept", "", "http://example.com:8080/a", "http://example.com:8080/a"},
		{"URL with user info: only the host is lowercased", "", "http://User@Example.COM/", "http://User@example.com"},

		// Fragment and trailing slash
		{"fragment removed", "", "https://example.com/a#section-2", "https://example.com/a"},
		{"trailing slash removed", "", "https://example.com/a/", "https://example.com/a"},
		{"root URL without slash", "", "https://example.com", "https://example.com"},
		{"root URL with slash is the same", "", "https://example.com/", "https://example.com"},
		{"root URL keeps the slash when it has a query string", "", "https://example.com/?q=1", "https://example.com/?q=1"},
		{"middle slash kept", "", "https://example.com/a/b", "https://example.com/a/b"},

		// Tracking parameters
		{"utm parameter removed", "", "https://example.com/a?utm_source=x&id=7", "https://example.com/a?id=7"},
		{"click identifiers removed", "", "https://example.com/a?fbclid=abc&gclid=def&p=1", "https://example.com/a?p=1"},
		{"tracking parameter names are case-insensitive", "", "https://example.com/a?UTM_Medium=social&p=1", "https://example.com/a?p=1"},
		{"spm family matched by prefix", "", "https://example.com/a?spm_id_from=333.1007&p=1", "https://example.com/a?p=1"},
		{"question mark removed when all parameters are tracking parameters", "", "https://example.com/a?utm_source=x&fbclid=y", "https://example.com/a"},
		{"only the path is left with just a fragment and tracking parameters", "", "https://example.com/a/?utm_campaign=x#top", "https://example.com/a"},

		// What is left unchanged
		{"other parameters keep their order", "", "https://example.com/a?z=1&a=2", "https://example.com/a?z=1&a=2"},
		{"other parameters keep their encoding", "", "https://example.com/a?q=a%2Bb%20c", "https://example.com/a?q=a%2Bb%20c"},
		{"www is not removed", "", "https://www.example.com/a", "https://www.example.com/a"},
		{"encoded equals sign and ampersand kept in the query string", "", "https://example.com/a?u=https%3A%2F%2Fx.y%2Fz%3Fa%3D1", "https://example.com/a?u=https%3A%2F%2Fx.y%2Fz%3Fa%3D1"},
		{"Chinese path stays escaped", "", "https://example.com/%E6%96%B0%E9%97%BB", "https://example.com/%E6%96%B0%E9%97%BB"},
		{"empty-valued parameter kept", "", "https://example.com/a?b=&c=1", "https://example.com/a?b=&c=1"},
		{"surrounding whitespace trimmed", "", "  https://example.com/a  ", "https://example.com/a"},

		// Relative URLs
		{"relative path resolved against base", "https://example.com/list/index.html", "item/1.html", "https://example.com/list/item/1.html"},
		{"root-relative path resolved against base", "https://example.com/list/", "/item/1.html", "https://example.com/item/1.html"},
		{"scheme-relative URL inherits the scheme of base", "https://example.com/a", "//other.com/b", "https://other.com/b"},
		{"dot segments in a relative URL are resolved", "https://example.com/a/b/c", "../d/./e.html", "https://example.com/a/d/e.html"},
		{"invalid base with an absolute URL", "not a url", "https://example.com/a", "https://example.com/a"},

		// Unusable input
		{"empty string", "", "", ""},
		{"whitespace only", "", "   ", ""},
		{"bare host name without a scheme is not a parseable URL", "", "example.com/a", ""},
		{"email address is not a page", "", "mailto:a@example.com", ""},
		{"script URL is not a page", "", "javascript:void(0)", ""},
		{"relative URL without base", "", "/a/b", ""},
		{"relative URL with an invalid base", "::bad", "a.html", ""},
		{"invalid percent-encoding", "", "https://example.com/%zz", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Canonical(tc.base, tc.ref); got != tc.want {
				t.Errorf("Canonical(%q, %q) = %q, want %q", tc.base, tc.ref, got, tc.want)
			}
		})
	}
}

// TestCanonicalSamePage verifies the purpose of canonicalization: every spelling of the same
// page maps to the same key.
func TestCanonicalSamePage(t *testing.T) {
	variants := []string{
		"https://example.com/news/1",
		"https://EXAMPLE.com/news/1/",
		"HTTPS://example.com:443/news/1/?utm_source=feed#comments",
		"https://example.com/news/1?fbclid=IwAR0&from=timeline",
	}
	first := Canonical("", variants[0])
	if first == "" {
		t.Fatalf("the first spelling should canonicalize, got an empty string")
	}
	for _, v := range variants[1:] {
		if got := Canonical("", v); got != first {
			t.Errorf("%q canonicalizes to %q, inconsistent with %q", v, got, first)
		}
	}
}

// TestCanonicalDistinctPages verifies that canonicalization does not go too far: when the
// parameters that identify the page differ, the keys must differ.
func TestCanonicalDistinctPages(t *testing.T) {
	pairs := [][2]string{
		{"https://example.com/a?id=1", "https://example.com/a?id=2"},
		{"https://example.com/a?__biz=Mz&mid=1&idx=1&sn=abc", "https://example.com/a?__biz=Mz&mid=1&idx=2&sn=abc"},
		{"https://example.com/a", "https://example.com/a/b"},
		{"http://example.com/a", "https://example.com/a"},
	}
	for _, p := range pairs {
		a, b := Canonical("", p[0]), Canonical("", p[1])
		if a == "" || a == b {
			t.Errorf("%q and %q canonicalize to the same value (%q), want different pages", p[0], p[1], a)
		}
	}
}

func TestHost(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"host name with port", "https://News.Example.com:8443/a", "news.example.com"},
		{"IPv6 address", "http://[::1]:8080/", "::1"},
		{"empty string", "", ""},
		{"unparseable", "::bad", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Host(tc.in); got != tc.want {
				t.Errorf("Host(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
