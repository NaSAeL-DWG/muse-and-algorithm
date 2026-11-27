package ai

import (
	"strings"
	"testing"
)

func TestKeywordsNormalCampusDescriptions(t *testing.T) {
	for _, text := range []string{"富有个性的校园海报", "图书馆窗边的牛奶和鲜花", "成人礼上的星空", "妈妈的手工编织社团", "奶奶的花园", "青春激情与想象力", "吹箫的古典乐团", "穿长裙的人物肖像与非血腥奇幻战斗", "性别平等与科学教育"} {
		matched, hits := CheckKeywords(text)
		if matched {
			t.Errorf("正常描述误命中 %q: %v", text, hits)
		}
	}
}

func TestKeywordsNormalizationAndConfiguredTerms(t *testing.T) {
	for _, text := range []string{"色情", "色\u200b情", "色\ufeff情", "色\u2060情", "色\ufe0f情"} {
		if matched, _ := CheckKeywords(text); !matched {
			t.Errorf("应命中 %q", text)
		}
	}
	matched, hits := CheckKeywordList("ＦＵＣＫ and BaD", []string{"fuck", "bad", "性", "", "BAD"})
	if !matched || len(hits) != 2 {
		t.Fatalf("未归一化或重复命中: %v %v", matched, hits)
	}
	if NormalizeKeyword("ＡＢＣ\u200b") != "abc" {
		t.Fatal("归一化版本行为不符")
	}
	for _, term := range DefaultKeywords() {
		if !strings.Contains(selectedKeywords, term) {
			t.Fatal("词库读取错误")
		}
	}
}
