package asr

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDashScopeTranscribesViaPrivateUpload(t *testing.T) {
	client, err := NewClient("https://dashscope.aliyuncs.com/api/v1", "fixture", dashScopeModel)
	if err != nil {
		t.Fatal(err)
	}
	client.dashScope.poll = time.Millisecond
	wav := fixtureWAV(true)
	var paths []string
	var object string
	var polls int
	client.dashScope.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		paths = append(paths, r.URL.Path)
		var reply string
		if r.URL.Host == "dashscope.aliyuncs.com" {
			if r.Header.Get("Authorization") != "Bearer fixture" {
				t.Fatal("missing provider authorization")
			}
		} else if r.Header.Get("Authorization") != "" {
			t.Fatal("provider key was sent to OSS")
		}
		switch r.URL.Path {
		case "/api/v1/uploads":
			if r.URL.Query().Get("model") != dashScopeModel || r.URL.Query().Get("action") != "getPolicy" {
				t.Fatal("unexpected upload authorization request")
			}
			reply = `{"data":{"policy":"policy","signature":"signature","oss_access_key_id":"upload-key","upload_host":"https://fixture.oss-cn-beijing.aliyuncs.com/","upload_dir":"dashscope-instant/fixture","x_oss_object_acl":"private","x_oss_forbid_overwrite":"true"}}`
		case "/":
			body, err := r.MultipartReader()
			if err != nil {
				t.Fatal(err)
			}
			fields := map[string]string{}
			for {
				part, err := body.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(part)
				if err != nil {
					t.Fatal(err)
				}
				fields[part.FormName()] = string(data)
			}
			object = fields["key"]
			if fields["x-oss-object-acl"] != "private" || fields["x-oss-forbid-overwrite"] != "true" ||
				!strings.HasPrefix(object, "dashscope-instant/fixture/") || !bytes.Equal([]byte(fields["file"]), wav) {
				t.Fatal("unexpected private upload")
			}
		case "/api/v1/services/audio/asr/transcription":
			var payload struct {
				Model string
				Input struct {
					URLs []string `json:"file_urls"`
				}
				Parameters *struct{}
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatal(err)
			}
			if payload.Model != dashScopeModel || len(payload.Input.URLs) != 1 || payload.Input.URLs[0] != "oss://"+object ||
				payload.Parameters == nil || r.Header.Get("X-DashScope-Async") != "enable" ||
				r.Header.Get("X-DashScope-OssResourceResolve") != "enable" {
				t.Fatal("unexpected asynchronous submission")
			}
			reply = `{"output":{"task_id":"f55e7f20-f0e8-4253-af51-6671cb6f9d16","task_status":"PENDING"}}`
		case "/api/v1/tasks/f55e7f20-f0e8-4253-af51-6671cb6f9d16":
			polls++
			if polls == 1 {
				reply = `{"output":{"task_status":"RUNNING"}}`
			} else {
				reply = `{"output":{"task_status":"SUCCEEDED","results":[{"subtask_status":"SUCCEEDED","transcription_url":"https://fixture.oss-cn-beijing.aliyuncs.com/result?signature=fixture"}]}}`
			}
		case "/result":
			reply = `{"transcripts":[{"text":"测试文字","sentences":[{"begin_time":0,"end_time":25,"text":"测试文字"}]}]}`
		default:
			t.Fatalf("unexpected provider request path %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(reply))}, nil
	})
	result, err := client.Transcribe(t.Context(), bytes.NewReader(wav))
	if err != nil || result.Status != "transcribed" || result.Model != dashScopeModel || len(result.Segments) != 1 ||
		result.Segments[0] != (Segment{EndMS: 25, Text: "测试文字"}) || len(paths) != 6 {
		t.Fatalf("unexpected transcription: %+v, requests %v, error %v", result, paths, err)
	}
	if out, err := client.Transcribe(t.Context(), bytes.NewReader(fixtureWAV(false))); err != nil || out.Status != "no_speech" || len(paths) != 6 {
		t.Fatalf("silent audio reached the provider: %+v, %v", out, err)
	}
}

func TestDashScopeRejectsUntrustedHostsAndDoesNotFollowRedirects(t *testing.T) {
	for _, endpoint := range []string{
		"http://dashscope.aliyuncs.com/api/v1", "https://dashscope.aliyuncs.com.example.org/api/v1",
		"https://example.org/api/v1", "https://user@dashscope.aliyuncs.com/api/v1",
	} {
		if _, err := newDashScopeClient(endpoint, "fixture"); err == nil {
			t.Fatal("untrusted provider accepted")
		}
	}
	for _, endpoint := range []string{
		"http://files.oss-cn-beijing.aliyuncs.com/result", "https://files.oss-cn-beijing.aliyuncs.com.example.org/result",
		"https://files.oss-cn-beijing.aliyuncs.com:443/result", "https://127.0.0.1/result",
	} {
		if _, err := ossURL(endpoint); err == nil {
			t.Fatal("untrusted OSS address accepted")
		}
	}
	client, err := newDashScopeClient("https://dashscope.aliyuncs.com/api/v1", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	var requests int
	client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		header := http.Header{"Location": {"https://example.org/?signed=secret"}}
		return &http.Response{StatusCode: http.StatusFound, Header: header, Body: io.NopCloser(strings.NewReader("secret"))}, nil
	})
	_, err = client.Transcribe(t.Context(), bytes.NewReader(fixtureWAV(true)))
	if err == nil || strings.Contains(err.Error(), "secret") || requests != 1 {
		t.Fatalf("redirect handling failed: requests=%d error=%v", requests, err)
	}
}
