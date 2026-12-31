package main

import (
	"reflect"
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
