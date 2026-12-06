package evaluation

import (
	"math"
	"slices"
	"strings"

	"videoassistant/backend/internal/agentservice"
)

func diagnostics(expected Expected, output *agentservice.TextFactResult) *Diagnostics {
	if output == nil {
		return nil
	}
	score := &Diagnostics{Abstained: output.Status == "insufficient_evidence", ExpectedAbstain: expected.MustAbstain, KeywordTotal: len(expected.Keywords)}
	if output.Additions != nil && output.Additions.SupplementStatus == agentservice.SupplementInsufficientEvidence {
		score.Abstained = true
	}
	var excerpts strings.Builder
	if output.Answer != nil {
		excerpts.WriteString(output.Answer.Message)
		for _, excerpt := range output.Answer.Excerpts {
			excerpts.WriteByte('\n')
			excerpts.WriteString(excerpt.Text)
		}
	}
	if output.Collaboration != nil {
		score.FrameCount = len(output.Collaboration.Frames)
		score.ConflictCount = len(output.Collaboration.Conflicts)
		for _, frame := range output.Collaboration.Frames {
			excerpts.WriteByte('\n')
			excerpts.WriteString(frame.Text)
		}
	}
	answer := strings.ToLower(excerpts.String())
	for _, keyword := range expected.Keywords {
		if strings.Contains(answer, strings.ToLower(keyword)) {
			score.KeywordMatches++
		}
	}
	if len(expected.ReferenceRanges) > 0 {
		var matched int
		for _, target := range expected.ReferenceRanges {
			if intersects(target, output) {
				matched++
			}
		}
		coverage := float64(matched) / float64(len(expected.ReferenceRanges))
		score.ReferenceCoverage = &coverage
	}
	return score
}

func intersects(target Range, output *agentservice.TextFactResult) bool {
	for _, cite := range output.Evidence {
		if cite.StartMS != nil && cite.EndMS != nil && *cite.StartMS < target.EndMS && *cite.EndMS > target.StartMS {
			return true
		}
	}
	if output.Collaboration != nil {
		for _, frame := range output.Collaboration.Frames {
			time := frame.TimestampUS / 1000
			if time >= target.StartMS && time < target.EndMS {
				return true
			}
		}
	}
	return false
}

func summarize(results []CaseResult) Metrics {
	metrics := Metrics{Total: len(results)}
	var queues, executions []int64
	var coverage float64
	for _, item := range results {
		if item.Human != nil && item.Human.Correct != nil && item.Human.Supported != nil {
			metrics.Reviewed++
			if *item.Human.Correct {
				metrics.Correct++
			}
			if *item.Human.Supported {
				metrics.Supported++
			}
		}
		if item.Diagnostics != nil && item.Diagnostics.ReferenceCoverage != nil {
			coverage += *item.Diagnostics.ReferenceCoverage
			metrics.CoverageScored++
		}
		if item.QueueMS != nil {
			queues = append(queues, *item.QueueMS)
		}
		if item.ExecutionMS != nil {
			executions = append(executions, *item.ExecutionMS)
		}
		metrics.ToolCalls += item.ToolCalls
		metrics.WebQueries += item.WebQueries
		for _, usage := range item.Usage {
			metrics.ModelCalls += usage.Calls
		}
		metrics.ActualTokens += item.Usage["actual"].Tokens
		metrics.EstimatedTokens += item.Usage["estimated"].Tokens
		metrics.UnknownTokens += item.Usage["unknown"].Tokens
		metrics.ReservedTokens += item.Usage["reserved"].Tokens
	}
	if metrics.CoverageScored > 0 {
		mean := coverage / float64(metrics.CoverageScored)
		metrics.CoverageMean = &mean
	}
	slices.Sort(queues)
	slices.Sort(executions)
	metrics.QueueP50MS, metrics.QueueP95MS = percentile(queues, .50), percentile(queues, .95)
	metrics.ExecutionP50MS, metrics.ExecutionP95MS = percentile(executions, .50), percentile(executions, .95)
	return metrics
}

func percentile(values []int64, p float64) *int64 {
	if len(values) == 0 {
		return nil
	}
	return &values[int(math.Ceil(float64(len(values))*p))-1]
}
