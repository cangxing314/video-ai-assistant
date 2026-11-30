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
	"strings"
	"unicode/utf8"
)

const maxWAVBytes = 25_000_000
const maxResponseBytes = 4 << 20

type Client struct {
	endpoint, apiKey, model string
	http                    *http.Client
}

type Transcript struct {
	Status     string    `json:"status"`
	Model      string    `json:"model"`
	DurationMS int64     `json:"duration_ms"`
	Language   string    `json:"language,omitempty"`
	Segments   []Segment `json:"segments"`
}

type Segment struct {
	StartMS int64  `json:"start_ms"`
	EndMS   int64  `json:"end_ms"`
	Text    string `json:"text"`
}

func NewClient(baseURL, apiKey, model string) (*Client, error) {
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

func (client *Client) Transcribe(ctx context.Context, audio io.Reader) (Transcript, error) {
	if err := ctx.Err(); err != nil {
		return Transcript{}, err
	}
	wav, err := io.ReadAll(io.LimitReader(audio, maxWAVBytes+1))
	if err != nil {
		return Transcript{}, fmt.Errorf("read ASR audio: %w", err)
	}
	if len(wav) > maxWAVBytes {
		return Transcript{}, errors.New("ASR WAV exceeds 25 MB")
	}
	samples, err := wavSamples(wav)
	if err != nil {
		return Transcript{}, err
	}
	// 16 kHz 单声道每毫秒有 16 个样本，每个样本占 2 字节。
	duration := int64((len(samples) + 31) / 32)
	transcript := Transcript{Status: "no_speech", Model: client.model, DurationMS: duration, Segments: []Segment{}}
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
