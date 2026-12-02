package tasks

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"testing"

	"github.com/google/uuid"

	"videoassistant/backend/internal/storage"
)

func TestWorkerReadsSRTAfterVerification(t *testing.T) {
	files, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	staging, source := storage.StagingKey(id), storage.SourceKey(id)
	data := []byte("1\n00:00:00,000 --> 00:00:01,000\n测试字幕")
	digest := sha256.Sum256(data)
	if err := files.Stage(t.Context(), staging, bytes.NewReader(data), int64(len(data)), digest[:], nil); err != nil {
		t.Fatal(err)
	}
	if _, err := files.Seal(t.Context(), staging, source, int64(len(data)), digest[:], func(string) (int64, error) {
		return 1000, nil
	}); err != nil {
		t.Fatal(err)
	}

	calls := 0
	worker := NewWorker(nil, files, nil, func(reader io.Reader, _ string) Outcome {
		calls++
		body, err := io.ReadAll(reader)
		if err != nil || !bytes.Equal(body, data) {
			t.Fatalf("解析器应收到已确认的字幕，实际读取 %q，错误 %v", body, err)
		}
		return Outcome{SubtitleCues: []SubtitleCue{{StartMS: 0, EndMS: 1000, Text: "测试字幕"}}}
	}, nil)
	attempt := Attempt{
		Stage: StagePrepare, SourceKey: source, ContentType: "application/x-subrip",
		Size: int64(len(data)), Digest: hex.EncodeToString(digest[:]),
	}
	if result := worker.process(t.Context(), attempt); calls != 1 || len(result.SubtitleCues) != 1 || result.ErrorCode != "" {
		t.Fatalf("通过校验的 SRT 应被解析一次，实际调用 %d 次，结果 %+v", calls, result)
	}
	attempt.Size++
	if result := worker.process(t.Context(), attempt); calls != 1 || result.ErrorCode != "SOURCE_INTEGRITY_MISMATCH" {
		t.Fatalf("文件校验失败时应跳过解析，实际调用 %d 次，结果 %+v", calls, result)
	}
}
