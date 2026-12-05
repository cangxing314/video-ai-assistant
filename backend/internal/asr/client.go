package asr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"videoassistant/backend/internal/observability"
)

const maxWAVBytes = 25_000_000
const maxResponseBytes = 4 << 20
const chunkPCMBytes = 10 * 60 * 1000 * pcmBytesPerMS

type Client struct {
	endpoint, apiKey, model string
	http                    *http.Client
	dashScope               *dashScopeClient
}

type Transcript struct {
	Status     string    `json:"status"`
	Model      string    `json:"model"`
	DurationMS int64     `json:"duration_ms"`
	Language   string    `json:"language,omitempty"`
	Languages  []string  `json:"languages,omitempty"`
	Segments   []Segment `json:"segments"`
}

type Segment struct {
	StartMS int64  `json:"start_ms"`
	EndMS   int64  `json:"end_ms"`
	Text    string `json:"text"`
}

func NewClient(baseURL, apiKey, model string) (*Client, error) {
	if model == dashScopeModel {
		client, err := newDashScopeClient(baseURL, apiKey)
		if err != nil {
			return nil, err
		}
		return &Client{model: model, dashScope: client}, nil
	}
	base, err := url.Parse(baseURL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" ||
		base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" {
		return nil, errors.New("ASR base URL must be an HTTP or HTTPS URL without credentials, query or fragment")
	}
	if strings.TrimSpace(model) == "" {
		return nil, errors.New("ASR model is required")
	}
	host := base.Hostname()
	if base.Scheme == "http" && !strings.EqualFold(host, "localhost") && !net.ParseIP(host).IsLoopback() {
		return nil, errors.New("ASR requests require HTTPS outside loopback")
	}
	return &Client{
		endpoint: base.JoinPath("audio", "transcriptions").String(), apiKey: apiKey, model: model,
		http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}, nil
}

func (client *Client) Transcribe(ctx context.Context, audio io.ReadSeeker) (_ Transcript, err error) {
	if client.dashScope != nil {
		defer func() { observability.ObserveModelCall(ctx, "asr", err) }()
		return client.dashScope.Transcribe(ctx, audio)
	}
	if err := ctx.Err(); err != nil {
		return Transcript{}, err
	}
	layout, err := readWAVLayout(ctx, audio)
	if err != nil {
		return Transcript{}, err
	}
	if layout.fileSize > maxWAVBytes {
		return client.transcribeChunks(ctx, audio, layout)
	}
	if _, err := audio.Seek(0, io.SeekStart); err != nil {
		return Transcript{}, err
	}
	wav := make([]byte, int(layout.fileSize))
	if _, err := io.ReadFull(audio, wav); err != nil {
		return Transcript{}, fmt.Errorf("read ASR audio: %w", err)
	}
	return client.transcribeWAV(ctx, wav, wav[layout.pcmOffset:layout.pcmOffset+layout.pcmSize])
}

func (client *Client) transcribeChunks(ctx context.Context, audio io.ReadSeeker, layout wavLayout) (Transcript, error) {
	if _, err := audio.Seek(layout.pcmOffset, io.SeekStart); err != nil {
		return Transcript{}, err
	}
	result := client.emptyTranscript(layout.pcmSize)
	buffer := make([]byte, wavHeaderSize+int(min(layout.pcmSize, chunkPCMBytes)))
	var languages []string
	for offset := int64(0); offset < layout.pcmSize; {
		if err := ctx.Err(); err != nil {
			return Transcript{}, err
		}
		size := int(min(layout.pcmSize-offset, chunkPCMBytes))
		wav := buffer[:wavHeaderSize+size]
		samples := wav[wavHeaderSize:]
		if _, err := io.ReadFull(audio, samples); err != nil {
			return Transcript{}, fmt.Errorf("read ASR audio chunk: %w", err)
		}
		writePCMHeader(wav, size)
		part, err := client.transcribeWAV(ctx, wav, samples)
		startMS := offset / pcmBytesPerMS
		if err != nil {
			return Transcript{}, fmt.Errorf("transcribe audio chunk at %d ms: %w", startMS, err)
		}
		// 每段的时间从零开始，加上已读样本对应的时长后才能对回原视频。
		for _, segment := range part.Segments {
			segment.StartMS += startMS
			segment.EndMS += startMS
			result.Segments = append(result.Segments, segment)
		}
		if part.Language != "" && !slices.Contains(languages, part.Language) {
			languages = append(languages, part.Language)
		}
		offset += int64(size)
	}
	if len(result.Segments) > 0 {
		result.Status = "transcribed"
	}
	if len(languages) == 1 {
		result.Language = languages[0]
	} else if len(languages) > 1 {
		result.Languages = languages
	}
	return result, nil
}

func (client *Client) emptyTranscript(pcmSize int64) Transcript {
	// 16 kHz 单声道每毫秒有 16 个样本，每个样本占 2 字节。
	duration := (pcmSize + pcmBytesPerMS - 1) / pcmBytesPerMS
	return Transcript{Status: "no_speech", Model: client.model, DurationMS: duration, Segments: []Segment{}}
}

func (client *Client) transcribeWAV(ctx context.Context, wav, samples []byte) (_ Transcript, err error) {
	if err := ctx.Err(); err != nil {
		return Transcript{}, err
	}
	transcript := client.emptyTranscript(int64(len(samples)))
	if isSilentPCM(samples) {
		return transcript, nil
	}

	body, contentType, err := transcriptionRequest(client.model, wav)
	if err != nil {
		return Transcript{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, client.endpoint, body)
	if err != nil {
		return Transcript{}, err
	}
	request.Header.Set("Content-Type", contentType)
	if client.apiKey != "" {
		request.Header.Set("Authorization", "Bearer "+client.apiKey)
	}
	defer func() { observability.ObserveModelCall(ctx, "asr", err) }()
	response, err := client.http.Do(request)
	if err != nil {
		return Transcript{}, fmt.Errorf("ASR request failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return Transcript{}, fmt.Errorf("ASR provider returned HTTP %d", response.StatusCode)
	}
	return readTranscript(response.Body, transcript)
}

func transcriptionRequest(model string, wav []byte) (*bytes.Buffer, string, error) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for _, field := range [][2]string{
		{"model", model}, {"response_format", "verbose_json"}, {"timestamp_granularities[]", "segment"},
	} {
		if err := form.WriteField(field[0], field[1]); err != nil {
			return nil, "", err
		}
	}
	file, err := form.CreateFormFile("file", "audio.wav")
	if err != nil {
		return nil, "", err
	}
	if _, err := file.Write(wav); err != nil {
		return nil, "", err
	}
	if err := form.Close(); err != nil {
		return nil, "", err
	}
	return &body, form.FormDataContentType(), nil
}

func readTranscript(body io.Reader, transcript Transcript) (Transcript, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxResponseBytes+1))
	if err != nil {
		return Transcript{}, fmt.Errorf("read ASR response: %w", err)
	}
	if len(data) > maxResponseBytes {
		return Transcript{}, errors.New("ASR response is too large")
	}
	var reply struct {
		Text     *string
		Language string
		Segments []struct {
			Start, End *float64
			Text       *string
		}
	}
	if !utf8.Valid(data) || json.Unmarshal(data, &reply) != nil || reply.Text == nil {
		return Transcript{}, errors.New("ASR provider did not return a valid transcription")
	}
	var previousStart int64
	for index, raw := range reply.Segments {
		if raw.Text == nil {
			return Transcript{}, fmt.Errorf("missing ASR text at segment %d", index)
		}
		text := strings.TrimSpace(*raw.Text)
		if text == "" {
			continue
		}
		if raw.Start == nil || raw.End == nil || *raw.Start < 0 || *raw.End <= *raw.Start ||
			*raw.End*1000 > float64(transcript.DurationMS)+0.5 {
			return Transcript{}, fmt.Errorf("invalid ASR timing at segment %d", index)
		}
		start := int64(math.Round(*raw.Start * 1000))
		end := int64(math.Round(*raw.End * 1000))
		if start < previousStart || start >= end || end > transcript.DurationMS {
			return Transcript{}, fmt.Errorf("invalid ASR timing at segment %d", index)
		}
		transcript.Segments = append(transcript.Segments, Segment{StartMS: start, EndMS: end, Text: text})
		previousStart = start
	}
	if len(transcript.Segments) == 0 {
		if strings.TrimSpace(*reply.Text) != "" {
			return Transcript{}, errors.New("ASR response contains text without timestamped segments")
		}
		return transcript, nil
	}
	transcript.Status = "transcribed"
	transcript.Language = strings.TrimSpace(reply.Language)
	return transcript, nil
}
