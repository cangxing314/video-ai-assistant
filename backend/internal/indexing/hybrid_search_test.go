package indexing

import (
	"maps"
	"slices"
	"testing"
)

func TestTranscriptTermsSupportsHanAndMixedCaseIdentifiers(t *testing.T) {
	got := transcriptTerms("选择 ＡＲＭ64 的 APK 包再提 Issues")
	want := map[string]int{"选择": 1, "arm64": 1, "apk": 1, "包再": 1, "再提": 1, "issue": 1}
	if !maps.Equal(got, want) {
		t.Fatalf("terms = %v; want %v", got, want)
	}
}

func TestTranscriptRankFusionKeepsBothSignalsAndDeduplicates(t *testing.T) {
	documents := []TranscriptSearchHit{
		{SegmentID: "intro", Content: "安卓手机操作系统"},
		{SegmentID: "installer", Content: "选 ARM64 的 APK 安装包"},
		{SegmentID: "generic", Content: "其他软件安装包"},
	}
	lexical := rankTranscriptTerms(documents, []string{"arm64", "安装", "apk"}, 3)
	if len(lexical) != 2 || lexical[0].SegmentID != "installer" {
		t.Fatalf("lexical results: %+v", lexical)
	}
	dense := []TranscriptSearchHit{documents[0], documents[1]}
	hits := fuseTranscriptRanks(dense, lexical, 3)
	var ids []string
	for _, hit := range hits {
		ids = append(ids, hit.SegmentID)
	}
	if !slices.Equal(ids, []string{"installer", "intro", "generic"}) || hits[0].Content != documents[1].Content {
		t.Fatalf("combined results: %+v", hits)
	}
}
