package console

import (
	"regexp"
	"sort"
	"strings"
	"testing"
)

var (
	// One message per line: 'key': 'text', or 'key': "text",
	msgLine = regexp.MustCompile(`^\s*'([A-Za-z0-9_.]+)':\s*(?:'((?:[^'\\]|\\.)*)'|"((?:[^"\\]|\\.)*)"),\s*$`)
	tCall   = regexp.MustCompile(`\bt\(\s*'([^']+)'`)
	// Any call of t whose first argument is not a literal key.
	tDynamic    = regexp.MustCompile(`\bt\(\s*[^'\s]`)
	placeholder = regexp.MustCompile(`\{(\w+)\}`)
)

func messageTable(t *testing.T, name string) map[string]string {
	t.Helper()
	data, err := assets.ReadFile("assets/js/" + name)
	if err != nil {
		t.Fatal(err)
	}
	msgs := map[string]string{}
	for i, line := range strings.Split(string(data), "\n") {
		trim := strings.TrimSpace(line)
		if !strings.HasPrefix(trim, "'") {
			continue
		}
		m := msgLine.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("%s:%d is not a 'key': 'text', line: %s", name, i+1, line)
		}
		if _, dup := msgs[m[1]]; dup {
			t.Fatalf("%s: %s is defined twice", name, m[1])
		}
		msgs[m[1]] = m[2] + m[3]
	}
	if len(msgs) == 0 {
		t.Fatalf("%s has no messages", name)
	}
	return msgs
}

func placeholders(s string) string {
	set := map[string]bool{}
	for _, m := range placeholder.FindAllStringSubmatch(s, -1) {
		set[m[1]] = true
	}
	var out []string
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// TestMessageTables checks that English and Chinese have the same keys
// and placeholders, and that every t('…') call in the assets names a key
// both tables have, and every key is used.
func TestMessageTables(t *testing.T) {
	en := messageTable(t, "msg-en.js")
	zh := messageTable(t, "msg-zh-CN.js")
	for k, v := range en {
		z, ok := zh[k]
		if !ok {
			t.Errorf("zh-CN lacks %s", k)
			continue
		}
		if placeholders(v) != placeholders(z) {
			t.Errorf("%s: placeholders differ: en {%s} zh-CN {%s}", k, placeholders(v), placeholders(z))
		}
		if strings.Contains(v, "|") && !strings.Contains(v, "{n}") {
			t.Errorf("%s has plural forms but no {n}", k)
		}
	}
	for k := range zh {
		if _, ok := en[k]; !ok {
			t.Errorf("en lacks %s", k)
		}
	}
	used := map[string]bool{}
	err := walkAssets(t, func(name string, data []byte) {
		if !strings.HasSuffix(name, ".js") || strings.HasSuffix(name, "/i18n.js") || strings.Contains(name, "/msg-") {
			return
		}
		for _, m := range tCall.FindAllStringSubmatch(string(data), -1) {
			used[m[1]] = true
			if _, ok := en[m[1]]; !ok {
				t.Errorf("%s uses t('%s'), which no table has", name, m[1])
			}
		}
		if loc := tDynamic.FindIndex(data); loc != nil {
			t.Errorf("%s calls t without a literal key: %q", name, data[loc[0]:min(len(data), loc[1]+40)])
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(used) == 0 {
		t.Fatal("no t('…') call found in the assets")
	}
	for k := range en {
		if !used[k] {
			t.Errorf("%s is in the tables but never used", k)
		}
	}
}
