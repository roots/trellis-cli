package rewrite

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
)

var toTest = Rules{Hosts: map[string]string{"example.com": "example.test", "www.example.com": "example.test"}, Scheme: "https"}

func TestValue(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"a URL", "https://example.com/page/", "https://example.test/page/"},
		{"a bare URL", "https://example.com", "https://example.test"},
		{"http becomes the target's scheme", "http://example.com/", "https://example.test/"},
		{"protocol-relative", "//example.com/a", "//example.test/a"},
		{"a redirect's domain", "https://www.example.com/a", "https://example.test/a"},
		{"a port", "https://example.com:8080/a", "https://example.test:8080/a"},
		{"HTML", `<a href="https://example.com/a">x</a> <img src='//example.com/b.jpg'>`, `<a href="https://example.test/a">x</a> <img src='//example.test/b.jpg'>`},
		{"srcset", "https://example.com/a.jpg 300w, https://example.com/b.jpg 600w", "https://example.test/a.jpg 300w, https://example.test/b.jpg 600w"},
		{"the end of a sentence", "See https://example.com.", "See https://example.test."},
		{"JSON", `{"url":"https:\/\/example.com\/a"}`, `{"url":"https:\/\/example.test\/a"}`},
		{"JSON in JSON", `{"u":"{\"url\":\"http:\\\/\\\/example.com\\\/a\"}"}`, `{"u":"{\"url\":\"https:\\\/\\\/example.test\\\/a\"}"}`},
		{"JSON's unicode escapes", `"https://example.com/a"`, `"https://example.test/a"`},
		{"all of it in unicode escapes", `"http://example.com"`, `"https://example.test"`},
		{"percent-encoded", "https://share.net/?u=http%3A%2F%2Fexample.com%2Fa", "https://share.net/?u=https%3A%2F%2Fexample.test%2Fa"},
		{"percent-encoded twice", "?u=http%253A%252F%252Fexample.com%252Fa", "?u=https%253A%252F%252Fexample.test%252Fa"},
		{"other schemes keep theirs", "wss://example.com/s", "wss://example.test/s"},

		{"another domain that starts the same", "https://example.com.au/ https://example.community/", "https://example.com.au/ https://example.community/"},
		{"another domain that ends the same", "https://myexample.com/ https://my-example.com/", "https://myexample.com/ https://my-example.com/"},
		{"a subdomain that isn't the site's", "https://shop.example.com/", "https://shop.example.com/"},
		{"an email address", "jane@example.com mailto:jane@example.com", "jane@example.com mailto:jane@example.com"},
		{"a user in a URL", "https://jane@example.com/", "https://jane@example.com/"},
		{"a domain on its own", "example.com", "example.com"},
		{"text", "We are example.com/about", "We are example.com/about"},
		{"one changes, one doesn't", "https://example.com.au https://example.com", "https://example.com.au https://example.test"},

		{"serialized", `a:1:{s:3:"url";s:22:"https://example.com/a/";}`, `a:1:{s:3:"url";s:23:"https://example.test/a/";}`},
		{"serialized string", `s:19:"https://example.com";`, `s:20:"https://example.test";`},
		{"lengths are bytes", `a:1:{i:0;s:25:"é https://example.com/ü";}`, `a:1:{i:0;s:26:"é https://example.test/ü";}`},
		{"serialized twice", `a:1:{i:0;s:27:"s:19:"https://example.com";";}`, `a:1:{i:0;s:28:"s:20:"https://example.test";";}`},
		{"an object", "O:3:\"Foo\":2:{s:6:\"\x00*\x00url\";s:19:\"https://example.com\";s:1:\"n\";N;}", "O:3:\"Foo\":2:{s:6:\"\x00*\x00url\";s:20:\"https://example.test\";s:1:\"n\";N;}"},
		{"every scalar", `a:6:{i:0;b:1;i:1;i:-5;i:2;d:0.1;i:3;d:INF;i:4;R:2;i:5;s:19:"https://example.com";}`, `a:6:{i:0;b:1;i:1;i:-5;i:2;d:0.1;i:3;d:INF;i:4;R:2;i:5;s:20:"https://example.test";}`},
		{"an enum", `a:2:{i:0;E:11:"Suit:Hearts";i:1;s:19:"https://example.com";}`, `a:2:{i:0;E:11:"Suit:Hearts";i:1;s:20:"https://example.test";}`},
		{"a class's own format is left alone", `a:2:{i:0;C:3:"Foo":19:{https://example.com}i:1;s:19:"https://example.com";}`, `a:2:{i:0;C:3:"Foo":19:{https://example.com}i:1;s:20:"https://example.test";}`},
		{"escaped strings are left alone", `a:2:{i:0;S:19:"https://\65xample.com";i:1;s:19:"https://example.com";}`, `a:2:{i:0;S:19:"https://\65xample.com";i:1;s:20:"https://example.test";}`},
		{"a quote in a string", `a:1:{i:0;s:29:"";s:1:"x";https://example.com";}`, `a:1:{i:0;s:30:"";s:1:"x";https://example.test";}`},
		{"text that only looks serialized", `a:1: see https://example.com`, `a:1: see https://example.test`},
		{"cut off", `a:2:{i:0;s:19:"https://example.com";`, `a:2:{i:0;s:19:"https://example.test";`},
		{"more after it", `s:19:"https://example.com"; and more`, `s:19:"https://example.test"; and more`},
		{"a length that overflows", `s:99999999999999999999:"https://example.com";`, `s:99999999999999999999:"https://example.test";`},
		{"a count that's too big", `a:999999999:{https://example.com}`, `a:999999999:{https://example.test}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := string(New(toTest).Value([]byte(c.in))); got != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
		})
	}
}

func TestScheme(t *testing.T) {
	r := New(Rules{Hosts: map[string]string{"example.com": "example.test"}, Scheme: "http"})
	if got := string(r.Value([]byte(`https://example.com https:\/\/example.com //example.com`))); got != `http://example.test http:\/\/example.test //example.test` {
		t.Error(got)
	}
	if r.URLs != 3 {
		t.Errorf("%d URLs", r.URLs)
	}
	// Counted once, also when it turns out not to be serialized.
	r = New(toTest)
	r.Value([]byte(`a:2:{i:0;s:19:"https://example.com";`))
	if r.URLs != 1 {
		t.Errorf("%d URLs in cut off data", r.URLs)
	}
}

// A new domain that contains the old one isn't rewritten again.
func TestContainsItself(t *testing.T) {
	r := New(Rules{Hosts: map[string]string{"example.com": "staging.example.com"}, Scheme: "https"})
	if got := string(r.Value([]byte("https://example.com/https://example.com"))); got != "https://staging.example.com/https://staging.example.com" {
		t.Error(got)
	}
}

func TestSubdomains(t *testing.T) {
	r := New(Rules{Hosts: map[string]string{"www.example.com": "www.example.test"}, Under: map[string]string{"example.com": "example.test"}, Scheme: "https"})
	for in, want := range map[string]string{
		"https://shop.example.com/": "https://shop.example.test/",
		"https://a.b.example.com/":  "https://a.b.example.test/",
		"https://www.example.com/":  "https://www.example.test/",
		"https://example.com.au/":   "https://example.com.au/",
		"https://brand.com/":        "https://brand.com/",
	} {
		if got := string(r.Value([]byte(in))); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}

func TestDeep(t *testing.T) {
	in := strings.Repeat("a:1:{i:0;", 100000) + `s:19:"https://example.com";` + strings.Repeat("}", 100000)
	if got := string(New(toTest).Value([]byte(in))); got != in {
		t.Error("data nested too deeply to check was changed")
	}
	in = `s:19:"https://example.com";`
	for range 600 {
		in = fmt.Sprintf(`s:%d:"%s";`, len(in), in)
	}
	if got := string(New(toTest).Value([]byte(in))); got != in {
		t.Error("data serialized too many times to check was changed")
	}
}

func copySQL(t *testing.T, r Rules, in string) (string, *Rewriter) {
	t.Helper()
	rw := New(r)
	var out bytes.Buffer
	if err := rw.Copy(&out, strings.NewReader(in)); err != nil {
		t.Fatal(err)
	}
	return out.String(), rw
}

func TestCopy(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"a row", "INSERT INTO `wp_posts` VALUES\n(1,'<a href=\\\"https://example.com/\\\">it\\'s</a>\\n',2);\n", "INSERT INTO `wp_posts` VALUES\n(1,'<a href=\\\"https://example.test/\\\">it\\'s</a>\\n',2);\n"},
		{"serialized", `(1,'a:1:{i:0;s:21:\"\"https://example.com\"\";}')`, `(1,'a:1:{i:0;s:22:\"\"https://example.test\"\";}')`},
		{"a doubled quote", `('it''s https://example.com')`, `('it\'s https://example.test')`},
		{"double quotes", `("https://example.com ""x""")`, `("https://example.test \"x\"")`},
		{"a backslash at the end", `('https://example.com\\','https://example.com')`, `('https://example.test\\','https://example.test')`},
		{"LIKE's escapes", `('https://example.com \% \_')`, `('https://example.test \\% \\_')`},
		{"control characters", `('https://example.com \0\r\Z\t\b')`, `('https://example.test \0\r\Z` + "\t\b" + `')`},
		{"comments aren't literals", "-- it's https://example.com\n# it's\n/* it's */ /*/ it's */ /**/('https://example.com')", "-- it's https://example.com\n# it's\n/* it's */ /*/ it's */ /**/('https://example.test')"},
		{"code in comments is", "/*!50003 SET x='https://example.com' */;/*M!100 SET x='https://example.com' */;", "/*!50003 SET x='https://example.test' */;/*M!100 SET x='https://example.test' */;"},
		{"minus isn't a comment", "(1--1,'https://example.com')", "(1--1,'https://example.test')"},
		{"a quote in an identifier", "INSERT INTO `it's;` VALUES ('https://example.com')", "INSERT INTO `it's;` VALUES ('https://example.test')"},
		{"a line break in a literal", "('a\nhttps://example.com')", "('a\\nhttps://example.test')"},
		{"nothing to do is byte for byte", "(_binary '\xff\xfe''\\0',0x00,'it''s \\q')", "(_binary '\xff\xfe''\\0',0x00,'it''s \\q')"},
		{"cut off in a literal", "('https://example.com", "('https://example.com"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got, _ := copySQL(t, toTest, c.in); got != c.want {
				t.Errorf("got  %q\nwant %q", got, c.want)
			}
		})
	}
}

// Literals and comments longer than the reader's buffer.
func TestCopyLong(t *testing.T) {
	pad := strings.Repeat("x", 3<<20)
	in := "/* it's " + pad + " */('" + pad + `\'` + pad + "https://example.com');-- it's " + pad + "\n('https://example.com')"
	if got, _ := copySQL(t, toTest, in); got != strings.ReplaceAll(in, "example.com", "example.test") {
		t.Error("long text came out wrong")
	}
	// A comment's end on either side of the buffer's.
	for n := 1<<20 - 8; n < 1<<20+8; n++ {
		in := "/*" + strings.Repeat("y", n) + "*/('https://example.com')"
		if got, _ := copySQL(t, toTest, in); !strings.HasSuffix(got, "('https://example.test')") {
			t.Fatalf("a %d-byte comment swallowed what's after it", n)
		}
	}
}

func TestNetwork(t *testing.T) {
	r := Rules{Hosts: map[string]string{"example.com": "example.test"}, Under: map[string]string{"example.com": "example.test"}, Scheme: "https", Network: true}
	in := "INSERT INTO `wp_blogs` VALUES\n(1,1,'example.com','/','2026-01-01 00:00:00'),(2,1,'shop.example.com','/','x'),(3,1,'brand.com','/','x');\n" +
		"INSERT INTO `wp_site` (`id`,`domain`,`path`) VALUES (1,'example.com','/');\n" +
		"INSERT INTO `wp_options` VALUES (1,'example.com');\n" +
		"INSERT INTO `wp_website` VALUES (1,'example.com');\n" +
		"INSERT INTO `site` VALUES (1,'example.com');"
	want := "INSERT INTO `wp_blogs` VALUES\n(1,1,'example.test','/','2026-01-01 00:00:00'),(2,1,'shop.example.test','/','x'),(3,1,'brand.com','/','x');\n" +
		"INSERT INTO `wp_site` (`id`,`domain`,`path`) VALUES (1,'example.test','/');\n" +
		"INSERT INTO `wp_options` VALUES (1,'example.com');\n" +
		"INSERT INTO `wp_website` VALUES (1,'example.com');\n" +
		"INSERT INTO `site` VALUES (1,'example.test');"
	got, rw := copySQL(t, r, in)
	if got != want {
		t.Errorf("got\n%s", got)
	}
	if fmt.Sprint(rw.Unknown) != "[brand.com]" {
		t.Errorf("unknown domains: %v", rw.Unknown)
	}
	// Only a network's.
	r.Network = false
	if got, _ := copySQL(t, r, in); got != in {
		t.Errorf("got\n%s", got)
	}
}

// phpValue is a random value and its serialization with from or to's URLs.
func phpValue(r *rand.Rand, depth int, url string) string {
	str := func(s string) string { return "s:" + strconv.Itoa(len(s)) + `:"` + s + `";` }
	text := func() string {
		words := []string{"é", `";`, "a:1:{", "\x00", "'", `\`, url, url + "/x", "plain"}
		var b strings.Builder
		for range r.IntN(4) {
			b.WriteString(words[r.IntN(len(words))] + " ")
		}
		return b.String()
	}
	if depth == 0 {
		switch r.IntN(4) {
		case 0:
			return "N;"
		case 1:
			return "i:" + strconv.Itoa(r.IntN(100)) + ";"
		}
		return str(text())
	}
	switch r.IntN(3) {
	case 0:
		return str(phpValue(r, depth-1, url)) // serialized again
	case 1:
		return `O:8:"stdClass":1:{` + str("k") + phpValue(r, depth-1, url) + "}"
	}
	n := r.IntN(4)
	var b strings.Builder
	fmt.Fprintf(&b, "a:%d:{", n)
	for i := range n {
		fmt.Fprintf(&b, "i:%d;%s", i, phpValue(r, depth-1, url))
	}
	return b.String() + "}"
}

// Rewriting a value gives what PHP would have serialized with the new
// URLs, through SQL's escaping too.
func TestRandomValues(t *testing.T) {
	for seed := range uint64(5000) {
		gen := func(url string) string { return phpValue(rand.New(rand.NewPCG(seed, 1)), int(seed%6), url) }
		from, want := gen("https://example.com"), gen("https://example.test")
		if got := string(New(toTest).Value([]byte(from))); got != want {
			t.Fatalf("seed %d\nfrom %q\ngot  %q\nwant %q", seed, from, got, want)
		}
		sql := func(v string) string { return "INSERT INTO `t` VALUES (1,'" + string(escape(nil, []byte(v))) + "');\n" }
		if got, _ := copySQL(t, toTest, sql(from)); got != sql(want) {
			t.Fatalf("seed %d in SQL\ngot  %q\nwant %q", seed, got, sql(want))
		}
	}
}

func FuzzCopy(f *testing.F) {
	f.Add([]byte(`('a:1:{i:0;s:19:\"https://example.com\";}')`))
	f.Add([]byte("-- x\n/* y */`z` 'https:\\/\\/example.com'"))
	f.Fuzz(func(t *testing.T, in []byte) {
		// Nothing to rewrite: nothing changes.
		var out bytes.Buffer
		if err := New(Rules{Hosts: map[string]string{"not-in-it.invalid": "x"}}).Copy(&out, bytes.NewReader(in)); err != nil || !bytes.Equal(out.Bytes(), in) {
			t.Fatalf("%v: %q became %q", err, in, out.Bytes())
		}
		out.Reset()
		if err := New(toTest).Copy(&out, bytes.NewReader(in)); err != nil {
			t.Fatal(err)
		}
		New(toTest).Value(in)
	})
}
