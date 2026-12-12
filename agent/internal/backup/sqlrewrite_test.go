package backup

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"
)

var stagingHosts = []HostPair{{"www.shop.test", "staging.shop.test"}, {"shop.test", "staging.shop.test"}}

func TestReplaceHosts(t *testing.T) {
	for in, want := range map[string]string{
		"https://shop.test/about":                   "https://staging.shop.test/about",
		"http://www.shop.test":                      "http://staging.shop.test",
		`<a href="//shop.test/x">`:                  `<a href="//staging.shop.test/x">`,
		`{"url":"https:\/\/shop.test\/a"}`:          `{"url":"https:\/\/staging.shop.test\/a"}`,
		"u=https%3A%2F%2Fshop.test%2Fa":             "u=https%3A%2F%2Fstaging.shop.test%2Fa",
		"mail admin@shop.test or shop.test":         "mail admin@shop.test or shop.test",
		"https://shop.test.evil.example/":           "https://shop.test.evil.example/",
		"https://shop.testing.example/":             "https://shop.testing.example/",
		"https://shop.test:8443/ https://shop.test": "https://staging.shop.test:8443/ https://staging.shop.test",
	} {
		if got := string(replaceHosts([]byte(in), stagingHosts)); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
	// back again: one host for all
	back := []HostPair{{"staging.shop.test", "www.shop.test"}}
	if got := string(replaceHosts([]byte("https://staging.shop.test/a"), back)); got != "https://www.shop.test/a" {
		t.Error(got)
	}
}

func TestRewriteSerialized(t *testing.T) {
	in := `a:3:{s:4:"home";s:17:"https://shop.test";i:0;a:1:{s:3:"url";s:19:"https://shop.test/x";}s:6:"nested";s:35:"a:1:{i:0;s:17:"https://shop.test";}";}`
	got := string(rewriteValue([]byte(in), stagingHosts, 0))
	want := `a:3:{s:4:"home";s:25:"https://staging.shop.test";i:0;a:1:{s:3:"url";s:27:"https://staging.shop.test/x";}s:6:"nested";s:43:"a:1:{i:0;s:25:"https://staging.shop.test";}";}`
	if got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
	obj := `O:8:"stdClass":2:{s:1:"a";b:1;s:1:"u";s:20:"https://shop.test/é";}`
	if got := string(rewriteValue([]byte(obj), stagingHosts, 0)); got != `O:8:"stdClass":2:{s:1:"a";b:1;s:1:"u";s:28:"https://staging.shop.test/é";}` {
		t.Error(got)
	}
	// not valid serialized data: replaced as text
	if got := string(rewriteValue([]byte(`a:1:{s:99:"https://shop.test";}`), stagingHosts, 0)); got != `a:1:{s:99:"https://staging.shop.test";}` {
		t.Error(got)
	}
	// checked by PHP itself when it is here
	if php, err := exec.LookPath("php"); err == nil {
		cmd := exec.Command(php, "-r", `$v = unserialize(stream_get_contents(STDIN)); echo $v === false ? "broken" : $v[0]["url"]." ".unserialize($v["nested"])[0];`)
		cmd.Stdin = strings.NewReader(want)
		if out, err := cmd.Output(); err != nil || string(out) != "https://staging.shop.test/x https://staging.shop.test" {
			t.Errorf("php: %q %v", out, err)
		}
	}
}

func TestRewriteMySQLDump(t *testing.T) {
	dump := "-- MySQL dump 10.13  Distrib 8.4, for Linux; it's a comment\n" +
		"/*!40101 SET NAMES utf8mb4 */;\n" +
		"CREATE TABLE `shop_wp` (`id` int, `note` varchar(9) DEFAULT 'it''s') COMMENT='table named like the db';\n" +
		"INSERT INTO `wp_options` VALUES (1,'siteurl','https://shop.test','yes'),(2,'w','a:1:{s:3:\\\"url\\\";s:19:\\\"https://shop.test/x\\\";}','yes'),(3,'esc','line\\none \\'q\\' \\\\ https://www.shop.test','no');\n" +
		"/*!50003 CREATE*/ /*!50017 DEFINER=`shop_wp`@`localhost`*/ /*!50003 TRIGGER t BEFORE INSERT ON `shop_wp`.`wp_posts` FOR EACH ROW SET @x = 1 */;;\n" +
		"USE `shop_wp`;\n"
	var out bytes.Buffer
	n, err := RewriteMySQLDump(strings.NewReader(dump), &out, stagingHosts, map[string]string{"shop_wp": "shop_wp_stg"})
	if err != nil || n != 3 {
		t.Fatalf("%d %v", n, err)
	}
	want := "-- MySQL dump 10.13  Distrib 8.4, for Linux; it's a comment\n" +
		"/*!40101 SET NAMES utf8mb4 */;\n" +
		"CREATE TABLE `shop_wp` (`id` int, `note` varchar(9) DEFAULT 'it''s') COMMENT='table named like the db';\n" +
		"INSERT INTO `wp_options` VALUES (1,'siteurl','https://staging.shop.test','yes'),(2,'w','a:1:{s:3:\\\"url\\\";s:27:\\\"https://staging.shop.test/x\\\";}','yes'),(3,'esc','line\\none \\'q\\' \\\\ https://staging.shop.test','no');\n" +
		"/*!50003 CREATE*/ /*!50017 DEFINER=`shop_wp_stg`@`localhost`*/ /*!50003 TRIGGER t BEFORE INSERT ON `shop_wp_stg`.`wp_posts` FOR EACH ROW SET @x = 1 */;;\n" +
		"USE `shop_wp_stg`;\n"
	if out.String() != want {
		t.Fatalf("\n got %s\nwant %s", out.String(), want)
	}
	// nothing to change: the same bytes
	out.Reset()
	if _, err := RewriteMySQLDump(strings.NewReader(dump), &out, nil, nil); err != nil || out.String() != dump {
		t.Fatalf("unchanged copy differs: %v\n%s", err, out.String())
	}
	if _, err := RewriteMySQLDump(strings.NewReader("INSERT INTO t VALUES ('cut"), &out, stagingHosts, nil); err == nil {
		t.Error("a cut dump went through")
	}
}

func TestHostOK(t *testing.T) {
	for h, ok := range map[string]bool{"shop.test": true, "staging.shop.test": true, "": false, "Shop.test": false, "-a.test": false, "a..test": false, "a.test/x": false} {
		if hostOK(h) != ok {
			t.Errorf("%q", h)
		}
	}
}
