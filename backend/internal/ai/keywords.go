package ai

import (
	_ "embed"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const KeywordNormalizationVersion = "nfkc-lower-format-v1"
const KeywordSourceVersion = "ldnoobw-5faf2ba42d7b1c0977169ec3611df25a3c08eb13-salon-v1"

//go:embed lexicon/selected-zh.txt
var selectedKeywords string

// NormalizeKeyword 统一NFKC、大小写，移除格式控制符、软连字符和变体选择符。
func NormalizeKeyword(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) || r == 0x00ad || r >= 0xfe00 && r <= 0xfe0f || r >= 0xe0100 && r <= 0xe01ef {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFKC.String(text))
}

// DefaultKeywords 返回副本，调用方可将词条及来源版本保存到配置快照。
func DefaultKeywords() []string {
	terms := []string{}
	for _, line := range strings.Split(selectedKeywords, "\n") {
		if term := strings.TrimSpace(line); term != "" {
			terms = append(terms, term)
		}
	}
	return terms
}

// CheckKeywords 使用固定精选词库，返回是否命中及命中的原始词条。
func CheckKeywords(text string) (bool, []string) { return CheckKeywordList(text, DefaultKeywords()) }

// CheckKeywordList 使用调用方已固定版本的自定义词库；忽略空词条和单字词条。
func CheckKeywordList(text string, terms []string) (bool, []string) {
	normalized := NormalizeKeyword(text)
	hits := []string{}
	seen := map[string]bool{}
	for _, term := range terms {
		needle := NormalizeKeyword(strings.TrimSpace(term))
		if utf8.RuneCountInString(needle) < 2 || seen[needle] {
			continue
		}
		if strings.Contains(normalized, needle) {
			hits = append(hits, term)
			seen[needle] = true
		}
	}
	return len(hits) > 0, hits
}
