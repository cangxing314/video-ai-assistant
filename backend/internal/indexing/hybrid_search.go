package indexing

import (
	"context"
	"maps"
	"math"
	"slices"
	"strings"
	"unicode"

	"videoassistant/backend/internal/transcript"
)

const TranscriptHybridRevision = "transcript-bm25-rrf-v1"

// Bound query-time scans. Larger publications continue using their vector index.
const maxHybridSegments = 4000

func hybridTranscriptHits(ctx context.Context, db transcript.Reader, publication TranscriptPublication,
	dense []TranscriptSearchHit, query string, limit int,
) ([]TranscriptSearchHit, error) {
	terms := slices.Sorted(maps.Keys(transcriptTerms(query)))
	if len(terms) == 0 {
		return dense, nil
	}
	documents, err := hybridDocuments(ctx, db, publication)
	if err != nil {
		return nil, err
	}
	if len(documents) == 0 || len(documents) > maxHybridSegments {
		return dense, nil
	}
	matches := rankTranscriptTerms(documents, terms, 2*limit)
	if len(matches) == 0 {
		return dense, nil
	}
	return fuseTranscriptRanks(dense, matches, limit), nil
}

func hybridDocuments(ctx context.Context, db transcript.Reader, publication TranscriptPublication) ([]TranscriptSearchHit, error) {
	// Read only the captured build's manifest in the caller's authorization snapshot.
	rows, err := db.QueryContext(ctx, `SELECT s.id, s.start_ms, s.end_ms, s.content
		FROM index_builds b
		JOIN JSON_TABLE(b.manifest, '$.segment_ids[*]' COLUMNS(segment_id CHAR(36) PATH '$')) m
		JOIN segments s ON s.id = CONVERT(m.segment_id USING ascii) COLLATE ascii_bin
			AND s.version_id = b.version_id AND s.modality = b.modality
		WHERE b.id = ? AND b.version_id = ? AND b.modality = ? AND b.expected_count <= ?
		ORDER BY s.ordinal LIMIT ?`, publication.BuildID, publication.VersionID, publication.Modality,
		maxHybridSegments, maxHybridSegments+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var documents []TranscriptSearchHit
	for rows.Next() {
		var row TranscriptSearchHit
		if err := rows.Scan(&row.SegmentID, &row.StartMS, &row.EndMS, &row.Content); err != nil {
			return nil, err
		}
		documents = append(documents, row)
	}
	return documents, rows.Err()
}

func transcriptTerms(text string) map[string]int {
	terms := make(map[string]int)
	var word strings.Builder
	addWord := func() {
		if word.Len() == 0 {
			return
		}
		token := word.String()
		if len(token) > 4 {
			token = strings.TrimSuffix(token, "s")
		}
		terms[token]++
		word.Reset()
	}
	var previousHan rune
	for _, char := range text {
		if char >= '！' && char <= '～' {
			char -= 0xFEE0
		}
		char = unicode.ToLower(char)
		if (char >= 'a' && char <= 'z') || (char >= '0' && char <= '9') {
			word.WriteByte(byte(char))
			previousHan = 0
			continue
		}
		addWord()
		if unicode.Is(unicode.Han, char) {
			if previousHan != 0 {
				terms[string([]rune{previousHan, char})]++
			}
			previousHan = char
		} else {
			previousHan = 0
		}
	}
	addWord()
	return terms
}

func rankTranscriptTerms(documents []TranscriptSearchHit, terms []string, limit int) []TranscriptSearchHit {
	type lexicalDocument struct {
		matches []int
		length  int
	}
	statistics := make([]lexicalDocument, len(documents))
	frequency := make([]int, len(terms))
	var totalLength int
	for i, document := range documents {
		tokens := transcriptTerms(document.Content)
		stats := lexicalDocument{matches: make([]int, len(terms))}
		for _, count := range tokens {
			stats.length += count
		}
		for j, term := range terms {
			stats.matches[j] = tokens[term]
			if stats.matches[j] > 0 {
				frequency[j]++
			}
		}
		totalLength += stats.length
		statistics[i] = stats
	}
	if totalLength == 0 {
		return nil
	}
	averageLength := float64(totalLength) / float64(len(documents))
	idf := make([]float64, len(frequency))
	for j, count := range frequency {
		idf[j] = math.Log1p((float64(len(documents)-count) + 0.5) / (float64(count) + 0.5))
	}
	// BM25 gives rare terms more weight while moderating long and repetitive excerpts.
	const k1, b = 1.2, 0.25
	var ranked []TranscriptSearchHit
	for i, stats := range statistics {
		normalizer := k1 * (1 - b + b*float64(stats.length)/averageLength)
		score := 0.0
		for j, count := range stats.matches {
			tf := float64(count)
			score += idf[j] * tf * (k1 + 1) / (tf + normalizer)
		}
		if score > 0 {
			row := documents[i]
			row.Score = score
			ranked = append(ranked, row)
		}
	}
	slices.SortStableFunc(ranked, higherTranscriptScore)
	return ranked[:min(limit, len(ranked))]
}

func fuseTranscriptRanks(dense, lexical []TranscriptSearchHit, limit int) []TranscriptSearchHit {
	// Reciprocal rank fusion combines rankings without mixing model and BM25 scores.
	const rankOffset = 10
	hits := make([]TranscriptSearchHit, 0, len(dense)+len(lexical))
	positions := make(map[string]int)
	for _, ranking := range [][]TranscriptSearchHit{dense, lexical} {
		for i, hit := range ranking {
			score := 1 / float64(rankOffset+i+1)
			if position, exists := positions[hit.SegmentID]; exists {
				hits[position].Score += score
			} else {
				positions[hit.SegmentID] = len(hits)
				hit.Score = score
				hits = append(hits, hit)
			}
		}
	}
	slices.SortStableFunc(hits, higherTranscriptScore)
	return hits[:min(limit, len(hits))]
}

func higherTranscriptScore(a, b TranscriptSearchHit) int {
	if a.Score > b.Score {
		return -1
	}
	if a.Score < b.Score {
		return 1
	}
	return 0
}
