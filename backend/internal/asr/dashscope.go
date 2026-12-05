package asr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const dashScopeModel = "qwen-audio-3.1-asr-flash-filetrans"
const dashScopeMaxDuration = 30 * time.Minute

type dashScopeClient struct {
	base *url.URL
	key  string
	http *http.Client
	poll time.Duration
}

func newDashScopeClient(baseURL, key string) (*dashScopeClient, error) {
	base, err := url.Parse(baseURL)
	if err != nil || !httpsURL(base) || !dashScopeAPIHost(base.Hostname()) ||
		(base.Path != "/api/v1" && base.Path != "/api/v1/") || base.RawPath != "" || base.RawQuery != "" || base.ForceQuery {
		return nil, errors.New("use an official DashScope HTTPS /api/v1 endpoint for file transcription")
	}
	if key == "" {
		return nil, errors.New("the DashScope transcription key is required")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &dashScopeClient{base: base, key: key, poll: 3 * time.Second, http: &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func httpsURL(u *url.URL) bool {
	return u != nil && u.Scheme == "https" && u.User == nil && u.Port() == "" && u.Fragment == "" && u.Opaque == ""
}

func dashScopeAPIHost(host string) bool {
	switch host {
	case "dashscope.aliyuncs.com", "dashscope-intl.aliyuncs.com":
		return true
	}
	workspace, domain, ok := strings.Cut(host, ".")
	return ok && workspace != "" && (domain == "cn-beijing.maas.aliyuncs.com" || domain == "ap-southeast-1.maas.aliyuncs.com")
}

func ossURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err == nil && httpsURL(u) {
		bucket, host, found := strings.Cut(u.Hostname(), ".")
		if found && bucket != "" && strings.HasPrefix(host, "oss-") &&
			strings.HasSuffix(host, ".aliyuncs.com") && strings.Count(host, ".") == 2 {
			return u, nil
		}
	}
	return nil, errors.New("DashScope returned an untrusted OSS address")
}

func (c *dashScopeClient) Transcribe(ctx context.Context, audio io.ReadSeeker) (Transcript, error) {
	layout, err := readWAVLayout(ctx, audio)
	if err != nil {
		return Transcript{}, err
	}
	duration := (layout.pcmSize + pcmBytesPerMS - 1) / pcmBytesPerMS
	if duration > dashScopeMaxDuration.Milliseconds() {
		return Transcript{}, errors.New("DashScope transcription audio exceeds 30 minutes")
	}
	result := Transcript{Status: "no_speech", Model: dashScopeModel, DurationMS: duration, Segments: []Segment{}}
	silent, err := scanSilence(ctx, audio, layout)
	if err != nil || silent {
		return result, err
	}
	if _, err := audio.Seek(0, io.SeekStart); err != nil {
		return Transcript{}, err
	}
	source, err := c.upload(ctx, audio, layout.fileSize)
	if err != nil {
		return Transcript{}, err
	}
	resultURL, err := c.transcriptionURL(ctx, source)
	if err != nil {
		return Transcript{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, resultURL.String(), nil)
	if err != nil {
		return Transcript{}, errors.New("could not prepare DashScope result download")
	}
	var document struct {
		Transcripts *[]struct {
			Text      string `json:"text"`
			Sentences []struct {
				Start *int64 `json:"begin_time"`
				End   *int64 `json:"end_time"`
				Text  string `json:"text"`
			} `json:"sentences"`
		} `json:"transcripts"`
	}
	if err := c.readJSON(request, "download result", &document); err != nil {
		return Transcript{}, err
	}
	if document.Transcripts == nil || len(*document.Transcripts) > 1 {
		return Transcript{}, errors.New("invalid DashScope result for mono audio")
	}
	for _, track := range *document.Transcripts {
		var previousStart int64
		for _, sentence := range track.Sentences {
			text := strings.TrimSpace(sentence.Text)
			if text == "" {
				continue
			}
			if sentence.Start == nil || sentence.End == nil || *sentence.Start < previousStart ||
				*sentence.Start >= *sentence.End || *sentence.End > duration {
				return Transcript{}, errors.New("invalid DashScope sentence timestamps")
			}
			result.Segments = append(result.Segments, Segment{StartMS: *sentence.Start, EndMS: *sentence.End, Text: text})
			previousStart = *sentence.Start
		}
		if len(result.Segments) == 0 && strings.TrimSpace(track.Text) != "" {
			return Transcript{}, errors.New("DashScope result contains text without sentence timestamps")
		}
	}
	if len(result.Segments) != 0 {
		result.Status = "transcribed"
	}
	return result, nil
}

func scanSilence(ctx context.Context, audio io.ReadSeeker, layout wavLayout) (bool, error) {
	if _, err := audio.Seek(layout.pcmOffset, io.SeekStart); err != nil {
		return false, err
	}
	var chunk [32 << 10]byte
	samples := io.LimitReader(audio, layout.pcmSize)
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		n, err := samples.Read(chunk[:])
		if !isSilentPCM(chunk[:n]) {
			return false, nil
		}
		if err == io.EOF {
			return true, nil
		}
		if err != nil {
			return false, err
		}
	}
}

func (c *dashScopeClient) upload(ctx context.Context, audio io.Reader, size int64) (string, error) {
	policyURL := c.base.JoinPath("uploads")
	policyURL.RawQuery = url.Values{"action": {"getPolicy"}, "model": {dashScopeModel}}.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, policyURL.String(), nil)
	if err != nil {
		return "", errors.New("could not prepare DashScope upload authorization")
	}
	request.Header.Set("Authorization", "Bearer "+c.key)
	var policy struct {
		Data struct {
			Policy    string `json:"policy"`
			Signature string `json:"signature"`
			AccessKey string `json:"oss_access_key_id"`
			Host      string `json:"upload_host"`
			Directory string `json:"upload_dir"`
			ACL       string `json:"x_oss_object_acl"`
			Overwrite string `json:"x_oss_forbid_overwrite"`
		} `json:"data"`
	}
	if err := c.readJSON(request, "authorize private upload", &policy); err != nil {
		return "", err
	}
	info := policy.Data
	host, err := ossURL(info.Host)
	if err != nil || info.ACL != "private" || info.Overwrite != "true" || info.Policy == "" ||
		info.Signature == "" || info.AccessKey == "" || !strings.HasPrefix(info.Directory, "dashscope-instant/") ||
		path.Clean(info.Directory) != info.Directory {
		return "", errors.New("invalid DashScope private upload policy")
	}
	object := path.Join(info.Directory, uuid.NewString()+".wav")
	var envelope bytes.Buffer
	form := multipart.NewWriter(&envelope)
	for _, field := range [][2]string{
		{"OSSAccessKeyId", info.AccessKey}, {"Signature", info.Signature}, {"policy", info.Policy},
		{"x-oss-object-acl", info.ACL}, {"x-oss-forbid-overwrite", info.Overwrite},
		{"key", object}, {"success_action_status", "200"},
	} {
		if err := form.WriteField(field[0], field[1]); err != nil {
			return "", err
		}
	}
	if _, err := form.CreateFormFile("file", "audio.wav"); err != nil {
		return "", err
	}
	prefix := bytes.Clone(envelope.Bytes())
	envelope.Reset()
	if err := form.Close(); err != nil {
		return "", err
	}
	request, err = http.NewRequestWithContext(ctx, http.MethodPost, host.String(),
		io.MultiReader(bytes.NewReader(prefix), io.LimitReader(audio, size), &envelope))
	if err != nil {
		return "", errors.New("could not prepare private OSS upload")
	}
	request.ContentLength = int64(len(prefix)+envelope.Len()) + size
	request.Header.Set("Content-Type", form.FormDataContentType())
	if err := c.readJSON(request, "upload audio", nil); err != nil {
		return "", err
	}
	return "oss://" + object, nil
}

func (c *dashScopeClient) transcriptionURL(ctx context.Context, source string) (*url.URL, error) {
	body, err := json.Marshal(struct {
		Model      string              `json:"model"`
		Input      map[string][]string `json:"input"`
		Parameters struct{}            `json:"parameters"`
	}{Model: dashScopeModel, Input: map[string][]string{"file_urls": {source}}})
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base.JoinPath("services/audio/asr/transcription").String(), bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("could not prepare DashScope transcription request")
	}
	request.Header.Set("Authorization", "Bearer "+c.key)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-DashScope-Async", "enable")
	request.Header.Set("X-DashScope-OssResourceResolve", "enable")
	var submitted struct {
		Output struct {
			ID string `json:"task_id"`
		} `json:"output"`
	}
	if err := c.readJSON(request, "submit transcription", &submitted); err != nil {
		return nil, err
	}
	// Polling only reads a submitted task. An uncertain submission is never retried here.
	taskID := submitted.Output.ID
	if id, err := uuid.Parse(taskID); err != nil || id.String() != taskID {
		return nil, errors.New("DashScope did not return a valid task ID")
	}
	ticker := time.NewTicker(c.poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base.JoinPath("tasks", taskID).String(), nil)
		if err != nil {
			return nil, errors.New("could not prepare DashScope task query")
		}
		request.Header.Set("Authorization", "Bearer "+c.key)
		var task struct {
			Output struct {
				Status  string `json:"task_status"`
				Results []struct {
					Status string `json:"subtask_status"`
					URL    string `json:"transcription_url"`
				} `json:"results"`
			} `json:"output"`
		}
		if err := c.readJSON(request, "query task", &task); err != nil {
			return nil, err
		}
		switch task.Output.Status {
		case "PENDING", "RUNNING":
			continue
		case "SUCCEEDED":
			if len(task.Output.Results) == 1 && task.Output.Results[0].Status == "SUCCEEDED" {
				return ossURL(task.Output.Results[0].URL)
			}
		}
		return nil, errors.New("DashScope did not complete transcription")
	}
}

func (c *dashScopeClient) readJSON(request *http.Request, action string, target any) error {
	response, err := c.http.Do(request)
	if err != nil {
		if request.Context().Err() != nil {
			return request.Context().Err()
		}
		return fmt.Errorf("DashScope %s connection failed", action)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("DashScope %s returned HTTP %d", action, response.StatusCode)
	}
	if target == nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil || len(data) > maxResponseBytes || !utf8.Valid(data) || json.Unmarshal(data, target) != nil {
		return fmt.Errorf("DashScope %s returned invalid JSON", action)
	}
	return nil
}
