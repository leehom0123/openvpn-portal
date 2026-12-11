package app

import (
	"strings"
	"testing"
)

const sampleV2 = `TIME,1732800000
TITLE,OpenVPN 2.6.13 x86_64
CLIENT_LIST,Common Name,Real Address,Bytes Received,Bytes Sent,Connected Since,Connected Since (time_t),Username,Client IP
CLIENT_LIST,libo-pc--u-0001,10.66.1.20:52311,1234,5678,Mon Nov 29 10:00:00 2026,1732867200,u-0001
ROUTING_TABLE,Virtual Address,Common Name,Real Address,Last Ref,Last Ref (time_t)
ROUTING_TABLE,10.99.0.71,libo-pc--u-0001,10.66.1.20:52311,1732867300,1732867300
GLOBAL_STATS,Max clients reached: 0
END
`

func TestSlug(t *testing.T) {
	cases := map[string]string{
		"Office PC":         "office-pc",
		"李博的笔记本":            "",
		"libo--pc__dev.one": "libo-pc-dev-one",
		"-ab-":              "ab",
		"iPhone 15 ":        "iphone-15",
	}
	for in, want := range cases {
		if got := slug(in); got != want {
			t.Errorf("slug(%q)=%q want %q", in, got, want)
		}
	}
}

func TestUniqueLabelSafe(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 60; i++ {
		l := uniqueLabel("李博 手机", i)
		if !labelRe.MatchString(l) || strings.Contains(l, "--") {
			t.Fatalf("bad label %q", l)
		}
		seen[l] = true
	}
	// 前缀相同也要靠后缀区分（同一次 attempt 编号可能重复，用不同名字验证基本形态）
	if len(seen) < 10 {
		t.Fatalf("labels too repetitive: %d", len(seen))
	}
}
