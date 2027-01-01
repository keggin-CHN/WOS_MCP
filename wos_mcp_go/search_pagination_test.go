package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseCnkiTotal(t *testing.T) {
	cases := []struct {
		name string
		html string
		want int
	}{
		{"pager em comma", `<span class="pagerTitleCell">共找到<em>1,234</em>条结果</span>`, 1234},
		{"pager wan", `<span class="pagerTitleCell">共找到<em>2.5万</em>条结果</span>`, 25000},
		{"hidden input", `<input type="hidden" id="totalCount" value="876" />`, 876},
		{"empty", `<div>no count</div>`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseCnkiTotal(parseDocString(tc.html))
			if got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}

func TestCnkiSearchTypeMap(t *testing.T) {
	want := map[string]string{
		"主题":  "SU",
		"篇名":  "TI",
		"关键词": "KY",
		"摘要":  "AB",
		"全文":  "FT",
		"作者":  "AU",
		"机构":  "AF",
	}
	for k, v := range want {
		if cnkiSearchTypeMap[k] != v {
			t.Fatalf("searchType %q mapped to %q, want %q", k, cnkiSearchTypeMap[k], v)
		}
	}
}

func TestSortWosRecordKeysNumeric(t *testing.T) {
	m := map[string]interface{}{"10": nil, "2": nil, "1": nil, "11": nil, "3": nil}
	got := sortWosRecordKeys(m)
	want := []string{"1", "2", "3", "10", "11"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestCnkiTurnPageAndVeriCodeDetection(t *testing.T) {
	html := `<input id="hidTurnPage" type="hidden" value="ABC+123==" />`
	if got := extractCnkiTurnPageToken(parseDocString(html)); got != "ABC+123==" {
		t.Fatalf("unexpected hidTurnPage token: %q", got)
	}
	if !isCnkiVeriCodeHTML(`<div name="vericodeForm"><img src="/kns8s/brief/verifycode?t=1"></div>`) {
		t.Fatal("expected vericodeForm HTML to be detected")
	}
	if isCnkiVeriCodeHTML(`<table class="result-table-list"></table>`) {
		t.Fatal("normal result table must not be flagged as vericodeForm")
	}

	p1 := buildCnkiGridPayload("Q", 1, 20, "")
	if !strings.Contains(p1, "boolSearch=true") || strings.Contains(p1, "turnpage=") {
		t.Fatalf("page 1 payload must use boolSearch=true without turnpage: %s", p1)
	}
	p2 := buildCnkiGridPayload("Q", 2, 20, "ABC+123==")
	if !strings.Contains(p2, "boolSearch=false") || !strings.Contains(p2, "turnpage=ABC%2B123%3D%3D") || !strings.Contains(p2, "curpage=2") {
		t.Fatalf("page 2 payload must use boolSearch=false and escaped turnpage: %s", p2)
	}

	cli := NewCnkiClient()
	cli.cacheTurnPageToken("AU|测试|20", "tok-1")
	if got := cli.getTurnPageToken("AU|测试|20"); got != "tok-1" {
		t.Fatalf("expected cached token tok-1, got %q", got)
	}
	cli.clearTurnPageToken("AU|测试|20")
	if got := cli.getTurnPageToken("AU|测试|20"); got != "" {
		t.Fatalf("expected cleared token, got %q", got)
	}
}
