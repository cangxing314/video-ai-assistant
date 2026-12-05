package summary

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"videoassistant/backend/internal/transcript"
)

const maxTranscriptBytes = 96 << 10

var ErrInputChanged = errors.New("summary input changed since it was prepared")
var ErrTranscriptTooLarge = errors.New("transcript is too large for a single summary request")

type Input struct {
	VersionID        string `json:"version_id"`
	TranscriptSHA256 string `json:"transcript_sha256"`
	RequestedModel   string `json:"requested_model"`
	PromptRevision   int    `json:"prompt_revision"`
	SegmentCount     int    `json:"segment_count"`
	Key              string `json:"input_key"`
}

type preparedInput struct {
	input    Input
	segments []transcript.Segment
	content  string
}

type summaryCue struct {
	StartMS int64  `json:"start_ms"`
	EndMS   int64  `json:"end_ms"`
	Text    string `json:"text"`
}

func (client *Client) DescribeInput(ctx context.Context, db transcript.Reader, ownerID, versionID string) (Input, error) {
	prepared, err := client.prepareInput(ctx, db, ownerID, versionID, "")
	return prepared.input, err
}

func (client *Client) prepareInput(ctx context.Context, db transcript.Reader, ownerID, versionID, expectedInputKey string) (preparedInput, error) {
	segments, err := transcript.ReadSegments(ctx, db, ownerID, versionID)
	if err != nil {
		return preparedInput{}, err
	}
	cues := make([]summaryCue, 0, len(segments))
	for _, segment := range segments {
		if text := strings.TrimSpace(segment.Text); text != "" {
			cues = append(cues, summaryCue{StartMS: segment.StartMS, EndMS: segment.EndMS, Text: text})
		}
	}
	if len(cues) == 0 {
		return preparedInput{}, transcript.ErrNoTranscript
	}
	content, err := json.Marshal(cues)
	if err != nil {
		return preparedInput{}, err
	}
	if len(content) > maxTranscriptBytes {
		return preparedInput{}, ErrTranscriptTooLarge
	}
	digest, err := transcript.Digest(segments)
	if err != nil {
		return preparedInput{}, err
	}
	// 把模型调用的配置和文字稿一起绑定到输入键。密钥只用于发请求。
	identity, err := json.Marshal(struct {
		OwnerID, VersionID, TranscriptSHA256, Endpoint, Model, Prompt string
		PromptRevision, MaxTokens                                     int
	}{
		OwnerID: ownerID, VersionID: versionID, TranscriptSHA256: digest,
		Endpoint: client.endpoint, Model: client.model, Prompt: summaryInstructions,
		PromptRevision: promptRevision, MaxTokens: maxSummaryTokens,
	})
	if err != nil {
		return preparedInput{}, err
	}
	key := fmt.Sprintf("%x", sha256.Sum256(identity))
	if expectedInputKey != "" && expectedInputKey != key {
		return preparedInput{}, ErrInputChanged
	}
	return preparedInput{
		input: Input{
			VersionID: versionID, TranscriptSHA256: digest, RequestedModel: client.model,
			PromptRevision: promptRevision, SegmentCount: len(cues), Key: key,
		},
		segments: segments, content: string(content),
	}, nil
}
